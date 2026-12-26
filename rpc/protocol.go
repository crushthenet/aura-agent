package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
)

// ErrClosed is returned when sending a command on a closed RPC client.
var ErrClosed = errors.New("rpc: client closed")

// Command represents an outgoing JSONL RPC command sent to Pi on stdin.
// Use Fields for command-specific parameters (e.g., message, provider, modelId).
type Command struct {
	ID     string
	Type   string
	Fields map[string]any
}

// MarshalJSON encodes the command as a flat JSON object containing "id", "type",
// and any extra command-specific fields.
func (c Command) MarshalJSON() ([]byte, error) {
	payload := make(map[string]any, len(c.Fields)+2)
	for k, v := range c.Fields {
		payload[k] = v
	}
	if c.ID != "" {
		payload["id"] = c.ID
	}
	payload["type"] = c.Type
	return json.Marshal(payload)
}

// Response represents a correlated command acknowledgment from Pi on stdout.
type Response struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command,omitempty"`
	Success bool            `json:"success"`
	Error   string          `json:"error,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// RawEvent represents a non-response JSONL record emitted by Pi on stdout.
type RawEvent struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"-"`
}

// EventHandler receives parsed non-response JSONL records from Pi.
type EventHandler func(ev RawEvent)

// Client manages JSONL framing, request/response ID correlation, and event
// routing over a pair of stdin/stdout streams.
type Client struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	logger *slog.Logger

	onEvent  EventHandler
	uiBridge *UIBridge

	writeMu sync.Mutex
	reqSeq  atomic.Uint64

	pendingMu sync.Mutex
	pending   map[string]chan Response
	closed    bool
	closeErr  error

	done     chan struct{}
	readOnce sync.Once
}

// NewClient creates a new RPC Client over the given stdin and stdout streams.
// Call StartReadLoop to begin draining stdout.
func NewClient(stdin io.WriteCloser, stdout io.ReadCloser, logger *slog.Logger, onEvent EventHandler, uiBridge *UIBridge) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		stdin:    stdin,
		stdout:   stdout,
		logger:   logger,
		onEvent:  onEvent,
		uiBridge: uiBridge,
		pending:  make(map[string]chan Response),
		done:     make(chan struct{}),
	}
}

// StartReadLoop spawns the continuous stdout JSONL reader goroutine.
// It uses bufio.Reader.ReadBytes('\n') so arbitrarily large JSONL lines (>64KB)
// are read without hitting bufio.Scanner token limits.
func (c *Client) StartReadLoop(ctx context.Context) {
	c.readOnce.Do(func() {
		go c.readLoop(ctx)
	})
}

// Done returns a channel that is closed when the stdout read loop exits.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// SendCommand stamps cmd with a unique monotonically increasing ID ("req-1", ...),
// writes it as a JSONL line to stdin, and waits for the correlated response record.
func (c *Client) SendCommand(ctx context.Context, cmd Command) (Response, error) {
	if cmd.Type == "" {
		return Response{}, errors.New("rpc: command type is required")
	}

	id := fmt.Sprintf("req-%d", c.reqSeq.Add(1))
	cmd.ID = id

	respCh := make(chan Response, 1)

	c.pendingMu.Lock()
	if c.closed {
		err := c.closeErr
		c.pendingMu.Unlock()
		if err == nil {
			err = ErrClosed
		}
		return Response{}, err
	}
	c.pending[id] = respCh
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}

	if err := c.SendRaw(cmd); err != nil {
		cleanup()
		return Response{}, err
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			c.pendingMu.Lock()
			err := c.closeErr
			c.pendingMu.Unlock()
			if err == nil {
				err = ErrClosed
			}
			return Response{}, err
		}
		if !resp.Success {
			msg := resp.Error
			if msg == "" {
				msg = "command failed"
			}
			return resp, fmt.Errorf("rpc: command %q failed: %s", cmd.Type, msg)
		}
		return resp, nil
	case <-ctx.Done():
		cleanup()
		return Response{}, ctx.Err()
	}
}

// SendRaw marshals v as a single JSON line terminated by '\n' and writes it to stdin.
func (c *Client) SendRaw(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("rpc: marshal payload: %w", err)
	}
	data = append(data, '\n')

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if c.stdin == nil {
		return ErrClosed
	}
	if _, err := c.stdin.Write(data); err != nil {
		return fmt.Errorf("rpc: write stdin: %w", err)
	}
	return nil
}

// CloseStdin closes the underlying stdin writer so Pi can flush and exit cleanly.
func (c *Client) CloseStdin() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.stdin == nil {
		return nil
	}
	err := c.stdin.Close()
	c.stdin = nil
	return err
}

func (c *Client) readLoop(ctx context.Context) {
	defer close(c.done)

	reader := bufio.NewReaderSize(c.stdout, 64*1024)
	var exitErr error

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimRight(line, "\r\n")
			if len(trimmed) > 0 {
				c.handleLine(ctx, trimmed)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				exitErr = err
				c.logger.Warn("rpc stdout read error", "error", err)
			}
			break
		}
	}

	c.failPending(exitErr)
}

func (c *Client) handleLine(ctx context.Context, line []byte) {
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		c.logger.Warn("rpc ignoring malformed jsonl line", "error", err)
		return
	}

	switch envelope.Type {
	case "response":
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			c.logger.Warn("rpc failed to decode response", "error", err)
			return
		}
		c.resolvePending(resp)

	case "extension_ui_request":
		if c.uiBridge != nil {
			var req UIRequest
			if err := json.Unmarshal(line, &req); err != nil {
				c.logger.Warn("rpc failed to decode extension_ui_request", "error", err)
				return
			}
			req.Raw = append(json.RawMessage(nil), line...)
			c.uiBridge.Handle(ctx, req, c.SendRaw)
			return
		}
		// Fall through to onEvent if no bridge was attached.
		c.emitEvent(envelope.Type, line)

	default:
		c.emitEvent(envelope.Type, line)
	}
}

func (c *Client) emitEvent(typ string, line []byte) {
	if c.onEvent == nil {
		return
	}
	rawCopy := append(json.RawMessage(nil), line...)
	c.onEvent(RawEvent{
		Type: typ,
		Raw:  rawCopy,
	})
}

func (c *Client) resolvePending(resp Response) {
	if resp.ID == "" {
		c.logger.Debug("rpc received response without id", "command", resp.Command)
		return
	}

	c.pendingMu.Lock()
	ch, ok := c.pending[resp.ID]
	if ok {
		delete(c.pending, resp.ID)
	}
	c.pendingMu.Unlock()

	if ok {
		ch <- resp
		close(ch)
	} else {
		c.logger.Debug("rpc received response for unknown or timed-out id", "id", resp.ID, "command", resp.Command)
	}
}

func (c *Client) failPending(err error) {
	c.pendingMu.Lock()
	c.closed = true
	if err != nil {
		c.closeErr = err
	} else {
		c.closeErr = ErrClosed
	}
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
}
