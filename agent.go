package auraagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/crushthenet/aura-agent/rpc"
	"github.com/crushthenet/aura-agent/tools"
)

// ErrNotStarted is returned when calling runtime methods before Start.
var ErrNotStarted = errors.New("auraagent: agent not started")

// Agent wraps a stateful `pi --mode rpc` subprocess with typed Go events,
// allowlist-only tool policies, and safe mid-run controls.
type Agent struct {
	cfg       Config
	logger    *slog.Logger
	transport *rpc.Transport
	uiBridge  *rpc.UIBridge

	mu      sync.Mutex
	started bool
	closed  bool

	listenersMu sync.RWMutex
	onMessage   []func(MessageEvent)
	onToolCall  []func(ToolEvent)
	onSettled   []func(SettledEvent)
	onError     []func(error)

	// Ordered event dispatch queue so callbacks execute synchronously in
	// arrival order without blocking the RPC stdout reader goroutine.
	eventCh      chan rpc.RawEvent
	dispatchDone chan struct{}
	dispatchOnce sync.Once

	settledMu      sync.Mutex
	settledWaiters map[chan struct{}]struct{}
}

// New validates cfg and constructs an Agent ready to be started with Start.
func New(cfg Config) (*Agent, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	var args []string
	var rawArgs bool
	if len(cfg.rawArgs) > 0 {
		// Validate policy even when running with rawArgs in tests.
		if _, err := cfg.buildCLIArgs(); err != nil {
			return nil, err
		}
		args = cfg.rawArgs
		rawArgs = true
	} else {
		var err error
		args, err = cfg.buildCLIArgs()
		if err != nil {
			return nil, err
		}
	}

	uiBridge := rpc.NewUIBridge(cfg.Logger, nil)

	a := &Agent{
		cfg:            cfg,
		logger:         cfg.Logger,
		uiBridge:       uiBridge,
		eventCh:        make(chan rpc.RawEvent, 256),
		dispatchDone:   make(chan struct{}),
		settledWaiters: make(map[chan struct{}]struct{}),
	}

	a.transport = rpc.NewTransport(rpc.TransportConfig{
		BinaryPath:      cfg.BinaryPath,
		Args:            args,
		RawArgs:         rawArgs,
		Dir:             cfg.Workspace,
		Env:             cfg.Env,
		Logger:          cfg.Logger,
		ShutdownTimeout: cfg.ShutdownTimeout,
		OnEvent:         a.enqueueEvent,
		UIBridge:        uiBridge,
	})

	return a, nil
}

// OnMessage registers a listener invoked for streamed assistant message events.
func (a *Agent) OnMessage(fn func(MessageEvent)) {
	if fn == nil {
		return
	}
	a.listenersMu.Lock()
	a.onMessage = append(a.onMessage, fn)
	a.listenersMu.Unlock()
}

// OnToolCall registers a listener invoked for tool execution start/update/end events.
func (a *Agent) OnToolCall(fn func(ToolEvent)) {
	if fn == nil {
		return
	}
	a.listenersMu.Lock()
	a.onToolCall = append(a.onToolCall, fn)
	a.listenersMu.Unlock()
}

// OnSettled registers a listener invoked when Pi emits agent_settled.
func (a *Agent) OnSettled(fn func(SettledEvent)) {
	if fn == nil {
		return
	}
	a.listenersMu.Lock()
	a.onSettled = append(a.onSettled, fn)
	a.listenersMu.Unlock()
}

// OnError registers a listener invoked when Pi emits an error event or exits unexpectedly.
func (a *Agent) OnError(fn func(error)) {
	if fn == nil {
		return
	}
	a.listenersMu.Lock()
	a.onError = append(a.onError, fn)
	a.listenersMu.Unlock()
}

// OnUIRequest registers a handler for extension_ui_request events.
// If no handler is registered, blocking dialogs are automatically cancelled.
func (a *Agent) OnUIRequest(fn UIRequestHandler) {
	a.uiBridge.SetHandler(fn)
}

// ValidateWorkspacePath verifies that target resolves strictly inside Config.Workspace.
func (a *Agent) ValidateWorkspacePath(target string) (string, error) {
	return tools.ValidatePath(a.cfg.Workspace, target)
}

// Start spawns the underlying `pi --mode rpc` subprocess and starts event dispatch.
func (a *Agent) Start(ctx context.Context) error {
	a.mu.Lock()
	if a.started {
		a.mu.Unlock()
		return errors.New("auraagent: already started")
	}
	if a.closed {
		a.mu.Unlock()
		return rpc.ErrClosed
	}

	if err := a.transport.Start(ctx); err != nil {
		a.mu.Unlock()
		return err
	}
	a.started = true
	a.mu.Unlock()

	a.dispatchOnce.Do(func() {
		go a.dispatchLoop()
	})

	// When stdout finishes draining, close eventCh so dispatchLoop drains cleanly.
	go func() {
		<-a.transport.Client().Done()
		close(a.eventCh)
	}()

	return nil
}

// Prompt sends a non-blocking user prompt to the agent.
func (a *Agent) Prompt(ctx context.Context, text string) error {
	if err := a.requireStarted(); err != nil {
		return err
	}
	_, err := a.transport.SendCommand(ctx, rpc.Command{
		Type:   "prompt",
		Fields: map[string]any{"message": text},
	})
	return err
}

// PromptAndWait sends a prompt and blocks until Pi emits agent_settled,
// the subprocess exits, or ctx is cancelled.
// Per Pi RPC guardrails, it waits strictly for agent_settled (not agent_end).
func (a *Agent) PromptAndWait(ctx context.Context, text string) error {
	if err := a.requireStarted(); err != nil {
		return err
	}

	waiter := a.registerSettledWaiter()
	defer a.unregisterSettledWaiter(waiter)

	if err := a.Prompt(ctx, text); err != nil {
		return err
	}

	select {
	case <-waiter:
		return nil
	case <-a.transport.Done():
		if err := a.transport.WaitErr(); err != nil {
			return fmt.Errorf("auraagent: subprocess exited before settling: %w", err)
		}
		return errors.New("auraagent: subprocess exited before agent_settled")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Steer injects a mid-run steering message into the active agent loop.
func (a *Agent) Steer(ctx context.Context, text string) error {
	if err := a.requireStarted(); err != nil {
		return err
	}
	_, err := a.transport.SendCommand(ctx, rpc.Command{
		Type:   "steer",
		Fields: map[string]any{"message": text},
	})
	return err
}

// Abort halts the active generation loop or tool execution.
func (a *Agent) Abort(ctx context.Context) error {
	if err := a.requireStarted(); err != nil {
		return err
	}
	_, err := a.transport.SendCommand(ctx, rpc.Command{
		Type: "abort",
	})
	return err
}

// SetModel switches the active provider and model mid-session.
func (a *Agent) SetModel(ctx context.Context, provider, model string) error {
	if err := a.requireStarted(); err != nil {
		return err
	}
	_, err := a.transport.SendCommand(ctx, rpc.Command{
		Type: "set_model",
		Fields: map[string]any{
			"provider": provider,
			"modelId":  model,
		},
	})
	return err
}

// Close gracefully shuts down the Pi subprocess and waits for event dispatch to finish.
func (a *Agent) Close() error {
	a.mu.Lock()
	if a.closed {
		started := a.started
		a.mu.Unlock()
		if started {
			<-a.dispatchDone
		}
		return nil
	}
	a.closed = true
	started := a.started
	a.mu.Unlock()

	if !started {
		return nil
	}

	err := a.transport.Close()
	<-a.dispatchDone
	return err
}

func (a *Agent) requireStarted() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return rpc.ErrClosed
	}
	if !a.started {
		return ErrNotStarted
	}
	return nil
}

func (a *Agent) enqueueEvent(ev rpc.RawEvent) {
	a.eventCh <- ev
}

func (a *Agent) dispatchLoop() {
	defer close(a.dispatchDone)

	for ev := range a.eventCh {
		switch {
		case ev.Type == "agent_settled":
			settled := SettledEvent{Raw: ev.Raw}
			a.listenersMu.RLock()
			listeners := slices.Clone(a.onSettled)
			a.listenersMu.RUnlock()
			for _, fn := range listeners {
				fn(settled)
			}
			a.notifySettledWaiters()

		default:
			if msgEv, ok := parseMessageEvent(ev); ok {
				a.listenersMu.RLock()
				listeners := slices.Clone(a.onMessage)
				a.listenersMu.RUnlock()
				for _, fn := range listeners {
					fn(msgEv)
				}
				continue
			}

			if toolEv, ok := parseToolEvent(ev); ok {
				a.listenersMu.RLock()
				listeners := slices.Clone(a.onToolCall)
				a.listenersMu.RUnlock()
				for _, fn := range listeners {
					fn(toolEv)
				}
				continue
			}

			if errEv, ok := parseErrorEvent(ev); ok {
				a.listenersMu.RLock()
				listeners := slices.Clone(a.onError)
				a.listenersMu.RUnlock()
				for _, fn := range listeners {
					fn(errEv)
				}
				continue
			}
		}
	}
}

func (a *Agent) registerSettledWaiter() chan struct{} {
	ch := make(chan struct{})
	a.settledMu.Lock()
	a.settledWaiters[ch] = struct{}{}
	a.settledMu.Unlock()
	return ch
}

func (a *Agent) unregisterSettledWaiter(ch chan struct{}) {
	a.settledMu.Lock()
	delete(a.settledWaiters, ch)
	a.settledMu.Unlock()
}

func (a *Agent) notifySettledWaiters() {
	a.settledMu.Lock()
	for ch := range a.settledWaiters {
		close(ch)
		delete(a.settledWaiters, ch)
	}
	a.settledMu.Unlock()
}
