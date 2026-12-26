package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestClientSendCommandCorrelation(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer outW.Close()

	var eventsMu sync.Mutex
	var events []RawEvent

	client := NewClient(inW, outR, testLogger(), func(ev RawEvent) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}, nil)
	client.StartReadLoop(context.Background())

	// Mock Pi reading two commands and replying out-of-order with an event in between.
	go func() {
		defer outW.Close()
		rd := bufio.NewReader(inR)

		var cmds []map[string]any
		for i := 0; i < 2; i++ {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				return
			}
			var m map[string]any
			if err := json.Unmarshal(line, &m); err != nil {
				return
			}
			cmds = append(cmds, m)
		}

		// Emit an async event first.
		_, _ = outW.Write([]byte(`{"type":"agent_start"}` + "\n"))

		// Reply to second command first, then first command (out-of-order correlation).
		resp2, _ := json.Marshal(Response{
			ID:      cmds[1]["id"].(string),
			Type:    "response",
			Command: cmds[1]["type"].(string),
			Success: true,
			Data:    json.RawMessage(`{"order":2}`),
		})
		resp1, _ := json.Marshal(Response{
			ID:      cmds[0]["id"].(string),
			Type:    "response",
			Command: cmds[0]["type"].(string),
			Success: true,
			Data:    json.RawMessage(`{"order":1}`),
		})
		_, _ = outW.Write(append(resp2, '\n'))
		_, _ = outW.Write(append(resp1, '\n'))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)

	var resp1, resp2 Response
	var err1, err2 error

	go func() {
		defer wg.Done()
		resp1, err1 = client.SendCommand(ctx, Command{
			Type:   "prompt",
			Fields: map[string]any{"message": "first"},
		})
	}()
	go func() {
		defer wg.Done()
		resp2, err2 = client.SendCommand(ctx, Command{
			Type:   "steer",
			Fields: map[string]any{"message": "second"},
		})
	}()

	wg.Wait()

	if err1 != nil {
		t.Fatalf("cmd 1 failed: %v", err1)
	}
	if err2 != nil {
		t.Fatalf("cmd 2 failed: %v", err2)
	}
	if resp1.ID == resp2.ID {
		t.Fatalf("expected distinct command IDs, got %q and %q", resp1.ID, resp2.ID)
	}
	if resp1.Command != "prompt" {
		t.Fatalf("expected resp1 command=prompt, got %q", resp1.Command)
	}
	if resp2.Command != "steer" {
		t.Fatalf("expected resp2 command=steer, got %q", resp2.Command)
	}

	_ = client.CloseStdin()
	<-client.Done()

	eventsMu.Lock()
	defer eventsMu.Unlock()
	if len(events) != 1 || events[0].Type != "agent_start" {
		t.Fatalf("expected 1 agent_start event, got %+v", events)
	}
}

func TestClientLargeLineExceedsScannerLimit(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer inW.Close()

	received := make(chan RawEvent, 1)
	client := NewClient(inW, outR, testLogger(), func(ev RawEvent) {
		received <- ev
	}, nil)
	client.StartReadLoop(context.Background())

	// Create a >128KB payload (well above bufio.Scanner's 64KB default limit).
	bigText := strings.Repeat("x", 150*1024)
	payload, err := json.Marshal(map[string]any{
		"type": "tool_execution_end",
		"data": bigText,
	})
	if err != nil {
		t.Fatalf("marshal big payload: %v", err)
	}

	go func() {
		_, _ = outW.Write(append(payload, '\n'))
		_ = outW.Close()
	}()

	select {
	case ev := <-received:
		if ev.Type != "tool_execution_end" {
			t.Fatalf("unexpected event type %q", ev.Type)
		}
		if len(ev.Raw) < 150*1024 {
			t.Fatalf("expected raw event > 150KB, got %d bytes", len(ev.Raw))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for large JSONL event")
	}

	<-client.Done()
}

func TestClientCommandFailureAndEOFUnblocksWaiters(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()

	client := NewClient(inW, outR, testLogger(), nil, nil)
	client.StartReadLoop(context.Background())

	go func() {
		rd := bufio.NewReader(inR)
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		var m map[string]any
		_ = json.Unmarshal(line, &m)

		// First command returns success: false.
		failResp, _ := json.Marshal(Response{
			ID:      m["id"].(string),
			Type:    "response",
			Command: "set_model",
			Success: false,
			Error:   "unknown model",
		})
		_, _ = outW.Write(append(failResp, '\n'))

		// Second command: close stdout before replying to verify waiter unblocks.
		_, _ = rd.ReadBytes('\n')
		_ = outW.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err := client.SendCommand(ctx, Command{Type: "set_model"})
	if err == nil || !strings.Contains(err.Error(), "unknown model") {
		t.Fatalf("expected unknown model error, got %v", err)
	}

	_, err = client.SendCommand(ctx, Command{Type: "abort"})
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed on EOF, got %v", err)
	}
}
