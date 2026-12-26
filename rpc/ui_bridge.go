package rpc

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
)

// UIRequest represents an extension_ui_request event emitted by Pi when an
// extension calls ctx.ui methods (e.g., confirm, select, input, editor, notify).
type UIRequest struct {
	Type        string          `json:"type"`
	ID          string          `json:"id"`
	Method      string          `json:"method"`
	Title       string          `json:"title,omitempty"`
	Message     string          `json:"message,omitempty"`
	Options     []string        `json:"options,omitempty"`
	Placeholder string          `json:"placeholder,omitempty"`
	Prefill     string          `json:"prefill,omitempty"`
	Timeout     int             `json:"timeout,omitempty"`
	StatusKey   string          `json:"statusKey,omitempty"`
	StatusText  string          `json:"statusText,omitempty"`
	NotifyType  string          `json:"notifyType,omitempty"`
	Raw         json.RawMessage `json:"-"`
}

// RequiresResponse reports whether this UI request blocks Pi until the host
// sends an extension_ui_response record.
func (r UIRequest) RequiresResponse() bool {
	switch r.Method {
	case "select", "confirm", "input", "editor":
		return true
	default:
		return false
	}
}

// UIResponse is sent back to Pi on stdin to resolve a blocking extension_ui_request.
type UIResponse struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Value     string `json:"value,omitempty"`
	Confirmed *bool  `json:"confirmed,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

// CancelUIResponse constructs a safe cancellation response for the given request ID.
func CancelUIResponse(id string) UIResponse {
	return UIResponse{
		Type:      "extension_ui_response",
		ID:        id,
		Cancelled: true,
	}
}

// UIHandler handles extension_ui_request events from Pi.
// For blocking dialog methods (select, confirm, input, editor), the returned
// UIResponse is written back to Pi. If the handler returns an error, the bridge
// automatically sends a cancellation response so Pi never deadlocks.
type UIHandler func(ctx context.Context, req UIRequest) (UIResponse, error)

// UIBridge safely intercepts extension_ui_request events. If no handler is
// registered, blocking dialogs are automatically denied/cancelled so the agent
// loop never hangs.
type UIBridge struct {
	mu      sync.RWMutex
	handler UIHandler
	logger  *slog.Logger
}

// NewUIBridge creates a UIBridge with an optional initial handler.
func NewUIBridge(logger *slog.Logger, handler UIHandler) *UIBridge {
	if logger == nil {
		logger = slog.Default()
	}
	return &UIBridge{
		handler: handler,
		logger:  logger,
	}
}

// SetHandler replaces the active UI request handler safely at runtime.
func (b *UIBridge) SetHandler(handler UIHandler) {
	b.mu.Lock()
	b.handler = handler
	b.mu.Unlock()
}

// Handle processes a single UIRequest, invoking send to transmit any required
// extension_ui_response back to Pi.
func (b *UIBridge) Handle(ctx context.Context, req UIRequest, send func(any) error) {
	b.mu.RLock()
	handler := b.handler
	b.mu.RUnlock()

	if handler == nil {
		if req.RequiresResponse() {
			b.logger.Debug("auto-cancelling unhandled extension_ui_request", "id", req.ID, "method", req.Method)
			if err := send(CancelUIResponse(req.ID)); err != nil {
				b.logger.Warn("failed to send auto-cancel extension_ui_response", "id", req.ID, "error", err)
			}
		}
		return
	}

	// Run user handler in a goroutine so slow interactive dialogs never stall
	// the stdout JSONL reader loop.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				b.logger.Error("panic in extension UI handler", "id", req.ID, "method", req.Method, "panic", r)
				if req.RequiresResponse() {
					_ = send(CancelUIResponse(req.ID))
				}
			}
		}()

		resp, err := handler(ctx, req)
		if !req.RequiresResponse() {
			return
		}
		if err != nil {
			b.logger.Warn("extension UI handler returned error; cancelling request", "id", req.ID, "method", req.Method, "error", err)
			resp = CancelUIResponse(req.ID)
		} else {
			resp.Type = "extension_ui_response"
			resp.ID = req.ID
		}

		if err := send(resp); err != nil {
			b.logger.Warn("failed to send extension_ui_response", "id", req.ID, "error", err)
		}
	}()
}
