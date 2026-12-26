package rpc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	defaultBinaryPath      = "pi"
	defaultShutdownTimeout = 3 * time.Second
	sigintGracePeriod      = 1 * time.Second
)

// TransportConfig configures the Pi RPC subprocess.
type TransportConfig struct {
	// BinaryPath is the path or name of the Pi executable. Defaults to "pi".
	BinaryPath string

	// Args are additional CLI arguments appended after "--mode rpc".
	// If RawArgs is true, Args are passed verbatim without prepending "--mode rpc".
	Args    []string
	RawArgs bool

	// Dir sets the subprocess working directory.
	Dir string

	// Env holds extra "KEY=VALUE" environment entries appended to os.Environ().
	Env []string

	// Logger receives subprocess stderr lines and transport diagnostics.
	Logger *slog.Logger

	// ShutdownTimeout is how long Close waits after closing stdin before
	// escalating to SIGINT and SIGKILL. Defaults to 3s.
	ShutdownTimeout time.Duration

	// OnEvent receives all non-response, non-UI JSONL events from stdout.
	OnEvent EventHandler

	// UIBridge handles extension_ui_request events. If nil, a default bridge
	// that auto-cancels unhandled dialogs is created.
	UIBridge *UIBridge
}

// Transport manages the lifecycle of a `pi --mode rpc` subprocess, its
// continuous stdout/stderr readers, and the JSONL RPC Client.
type Transport struct {
	cfg    TransportConfig
	logger *slog.Logger

	mu       sync.Mutex
	cmd      *exec.Cmd
	client   *Client
	started  bool
	closed   bool
	waitDone chan struct{}
	waitErr  error

	stderrDone chan struct{}
}

// NewTransport constructs a Transport without starting the subprocess yet.
func NewTransport(cfg TransportConfig) *Transport {
	if cfg.BinaryPath == "" {
		cfg.BinaryPath = defaultBinaryPath
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = defaultShutdownTimeout
	}
	if cfg.UIBridge == nil {
		cfg.UIBridge = NewUIBridge(cfg.Logger, nil)
	}
	return &Transport{
		cfg:    cfg,
		logger: cfg.Logger,
	}
}

// Client returns the underlying RPC Client once Start has succeeded.
func (t *Transport) Client() *Client {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.client
}

// UIBridge returns the transport's UIBridge so callers can attach or swap UI handlers.
func (t *Transport) UIBridge() *UIBridge {
	return t.cfg.UIBridge
}

// Start spawns the Pi subprocess and immediately starts continuous stdout and
// stderr draining goroutines.
func (t *Transport) Start(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.started {
		return errors.New("rpc: transport already started")
	}
	if t.closed {
		return ErrClosed
	}

	var args []string
	if t.cfg.RawArgs {
		args = append(args, t.cfg.Args...)
	} else {
		args = append([]string{"--mode", "rpc"}, t.cfg.Args...)
	}

	cmd := exec.Command(t.cfg.BinaryPath, args...)
	if t.cfg.Dir != "" {
		cmd.Dir = t.cfg.Dir
	}
	if len(t.cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), t.cfg.Env...)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("rpc: create stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("rpc: create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("rpc: create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("rpc: start %q: %w", t.cfg.BinaryPath, err)
	}

	client := NewClient(stdin, stdout, t.logger, t.cfg.OnEvent, t.cfg.UIBridge)
	waitDone := make(chan struct{})
	stderrDone := make(chan struct{})

	t.cmd = cmd
	t.client = client
	t.started = true
	t.waitDone = waitDone
	t.stderrDone = stderrDone

	// Start draining stderr immediately so the OS pipe buffer never fills and stalls Pi.
	go t.drainStderr(stderr, stderrDone)

	// Start draining stdout immediately.
	client.StartReadLoop(ctx)

	// Wait for pipes to finish draining before calling cmd.Wait (per os/exec contract).
	go func() {
		<-client.Done()
		<-stderrDone
		err := cmd.Wait()
		t.mu.Lock()
		t.waitErr = err
		t.mu.Unlock()
		close(waitDone)
	}()

	return nil
}

// Done returns a channel that is closed after the subprocess exits and all pipes
// have been drained.
func (t *Transport) Done() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waitDone
}

// WaitErr returns the subprocess exit error after Done() is closed.
func (t *Transport) WaitErr() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waitErr
}

// SendCommand forwards an RPC command to the underlying Client.
func (t *Transport) SendCommand(ctx context.Context, cmd Command) (Response, error) {
	c := t.Client()
	if c == nil {
		return Response{}, errors.New("rpc: transport not started")
	}
	return c.SendCommand(ctx, cmd)
}

// Close performs a graceful shutdown:
// 1. Closes stdin so Pi can flush and exit cleanly.
// 2. Waits up to ShutdownTimeout for normal exit.
// 3. Sends SIGINT as a soft fallback, then SIGKILL if still running.
func (t *Transport) Close() error {
	t.mu.Lock()
	if t.closed {
		waitDone := t.waitDone
		t.mu.Unlock()
		if waitDone != nil {
			<-waitDone
		}
		return nil
	}
	t.closed = true
	started := t.started
	client := t.client
	cmd := t.cmd
	waitDone := t.waitDone
	t.mu.Unlock()

	if !started || cmd == nil {
		return nil
	}

	// Step 1: Close stdin so Pi exits cleanly.
	_ = client.CloseStdin()

	// Step 2: Wait briefly for graceful exit.
	timer := time.NewTimer(t.cfg.ShutdownTimeout)
	defer timer.Stop()

	select {
	case <-waitDone:
		return nil
	case <-timer.C:
	}

	// Step 3: Send SIGINT and wait a short grace period.
	if cmd.Process != nil {
		t.logger.Debug("rpc subprocess did not exit after stdin close; sending SIGINT")
		_ = cmd.Process.Signal(os.Interrupt)
	}

	sigintTimer := time.NewTimer(sigintGracePeriod)
	defer sigintTimer.Stop()

	select {
	case <-waitDone:
		return nil
	case <-sigintTimer.C:
	}

	// Step 4: Force kill as final fallback.
	if cmd.Process != nil {
		t.logger.Warn("rpc subprocess did not exit after SIGINT; sending SIGKILL")
		_ = cmd.Process.Kill()
	}

	<-waitDone
	return nil
}

func (t *Transport) drainStderr(r io.Reader, done chan struct{}) {
	defer close(done)

	reader := bufio.NewReaderSize(r, 16*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			msg := string(bytes.TrimRight(line, "\r\n"))
			if msg != "" {
				t.logger.Debug("pi stderr", "line", msg)
			}
		}
		if err != nil {
			return
		}
	}
}
