package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestHelperProcess acts as a lightweight mock Pi RPC subprocess when invoked
// with GO_WANT_HELPER_PROCESS=1.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}

	// Write a line to stderr to exercise stderr draining.
	fmt.Fprintln(os.Stderr, "mock pi rpc started")

	rd := bufio.NewReader(os.Stdin)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			var cmd map[string]any
			if uErr := json.Unmarshal(line, &cmd); uErr == nil {
				id, _ := cmd["id"].(string)
				typ, _ := cmd["type"].(string)
				resp := Response{
					ID:      id,
					Type:    "response",
					Command: typ,
					Success: true,
				}
				b, _ := json.Marshal(resp)
				fmt.Fprintln(os.Stdout, string(b))
			}
		}
		if err != nil {
			// Exit cleanly on stdin EOF.
			os.Exit(0)
		}
	}
}

func TestTransportLifecycleAndGracefulClose(t *testing.T) {
	tr := NewTransport(TransportConfig{
		BinaryPath:      os.Args[0],
		Args:            []string{"-test.run=TestHelperProcess"},
		RawArgs:         true,
		Env:             []string{"GO_WANT_HELPER_PROCESS=1"},
		Logger:          testLogger(),
		ShutdownTimeout: 2 * time.Second,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := tr.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	resp, err := tr.SendCommand(ctx, Command{
		Type:   "prompt",
		Fields: map[string]any{"message": "hello"},
	})
	if err != nil {
		t.Fatalf("SendCommand failed: %v", err)
	}
	if !resp.Success || resp.Command != "prompt" {
		t.Fatalf("unexpected response: %+v", resp)
	}

	if err := tr.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	select {
	case <-tr.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("transport did not finish after Close")
	}

	if err := tr.WaitErr(); err != nil {
		t.Fatalf("expected clean exit on stdin EOF, got %v", err)
	}
}
