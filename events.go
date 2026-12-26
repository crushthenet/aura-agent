package auraagent

import (
	"encoding/json"
	"errors"

	"github.com/crushthenet/aura-agent/rpc"
)

// UIRequestEvent aliases rpc.UIRequest for downstream handlers.
type UIRequestEvent = rpc.UIRequest

// UIResponse aliases rpc.UIResponse for downstream handlers.
type UIResponse = rpc.UIResponse

// UIRequestHandler handles interactive extension_ui_request prompts from Pi.
type UIRequestHandler = rpc.UIHandler

// MessageEvent represents a streamed assistant message update from Pi.
type MessageEvent struct {
	// Kind is the granular event type (e.g., "text_delta", "thinking_delta",
	// "text_end", "message_start", "message_end").
	Kind string

	// Role is the message role when reported (typically "assistant").
	Role string

	// Delta contains the incremental text or thinking chunk for delta events.
	Delta string

	// Text contains completed content when provided by Pi (e.g., on text_end).
	Text string

	// Raw holds the original JSONL event payload.
	Raw json.RawMessage
}

// ToolEvent represents tool execution lifecycle updates from Pi.
type ToolEvent struct {
	// Phase is "start", "update", or "end".
	Phase string

	// ToolCallID identifies the specific tool invocation.
	ToolCallID string

	// ToolName is the name of the invoked tool.
	ToolName string

	// Args holds the JSON arguments passed to the tool.
	Args json.RawMessage

	// PartialResult holds incremental output during "update" events.
	PartialResult json.RawMessage

	// Result holds the final tool output on "end" events.
	Result json.RawMessage

	// IsError indicates whether the tool execution failed on "end" events.
	IsError bool

	// Raw holds the original JSONL event payload.
	Raw json.RawMessage
}

// SettledEvent is emitted when Pi fires agent_settled, indicating the agent
// loop (including any retries, compaction, or queued follow-ups) is fully idle.
type SettledEvent struct {
	Raw json.RawMessage
}

func parseMessageEvent(raw rpc.RawEvent) (MessageEvent, bool) {
	switch raw.Type {
	case "message_update":
		var payload struct {
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
			AssistantMessageEvent struct {
				Type    string `json:"type"`
				Delta   string `json:"delta"`
				Content string `json:"content"`
			} `json:"assistantMessageEvent"`
		}
		if err := json.Unmarshal(raw.Raw, &payload); err != nil {
			return MessageEvent{}, false
		}
		kind := payload.AssistantMessageEvent.Type
		if kind == "" {
			kind = "message_update"
		}
		return MessageEvent{
			Kind:  kind,
			Role:  payload.Message.Role,
			Delta: payload.AssistantMessageEvent.Delta,
			Text:  payload.AssistantMessageEvent.Content,
			Raw:   raw.Raw,
		}, true

	case "message_start", "message_end":
		var payload struct {
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		}
		_ = json.Unmarshal(raw.Raw, &payload)
		return MessageEvent{
			Kind: raw.Type,
			Role: payload.Message.Role,
			Raw:  raw.Raw,
		}, true

	default:
		return MessageEvent{}, false
	}
}

func parseToolEvent(raw rpc.RawEvent) (ToolEvent, bool) {
	var phase string
	switch raw.Type {
	case "tool_execution_start":
		phase = "start"
	case "tool_execution_update":
		phase = "update"
	case "tool_execution_end":
		phase = "end"
	default:
		return ToolEvent{}, false
	}

	var payload struct {
		ToolCallID    string          `json:"toolCallId"`
		ToolName      string          `json:"toolName"`
		Args          json.RawMessage `json:"args"`
		PartialResult json.RawMessage `json:"partialResult"`
		Result        json.RawMessage `json:"result"`
		IsError       bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw.Raw, &payload); err != nil {
		return ToolEvent{}, false
	}

	return ToolEvent{
		Phase:         phase,
		ToolCallID:    payload.ToolCallID,
		ToolName:      payload.ToolName,
		Args:          payload.Args,
		PartialResult: payload.PartialResult,
		Result:        payload.Result,
		IsError:       payload.IsError,
		Raw:           raw.Raw,
	}, true
}

func parseErrorEvent(raw rpc.RawEvent) (error, bool) {
	if raw.Type != "error" {
		return nil, false
	}
	var payload struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw.Raw, &payload)
	msg := payload.Error
	if msg == "" {
		msg = payload.Message
	}
	if msg == "" {
		msg = "agent reported an unknown error"
	}
	return errors.New(msg), true
}
