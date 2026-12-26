package auraagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crushthenet/aura-agent/rpc"
	"github.com/crushthenet/aura-agent/tools"
)

// TestHelperAgentProcess simulates a `pi --mode rpc` subprocess for Agent tests.
func TestHelperAgentProcess(t *testing.T) {
	if os.Getenv("GO_WANT_AGENT_HELPER") != "1" {
		return
	}

	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintln(os.Stdout, string(b))
	}

	rd := bufio.NewReader(os.Stdin)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 {
			var cmd map[string]any
			if uErr := json.Unmarshal(line, &cmd); uErr == nil {
				typ, _ := cmd["type"].(string)
				id, _ := cmd["id"].(string)

				switch typ {
				case "prompt":
					writeJSON(rpc.Response{
						ID:      id,
						Type:    "response",
						Command: "prompt",
						Success: true,
					})
					// Emit tool call, streamed deltas, agent_end, a brief pause, then agent_settled.
					writeJSON(map[string]any{
						"type":       "tool_execution_start",
						"toolCallId": "tc-1",
						"toolName":   "read",
						"args":       map[string]any{"path": "README.md"},
					})
					writeJSON(map[string]any{
						"type":       "tool_execution_end",
						"toolCallId": "tc-1",
						"toolName":   "read",
						"result":     map[string]any{"content": "ok"},
						"isError":    false,
					})
					writeJSON(map[string]any{
						"type": "message_update",
						"message": map[string]any{
							"role": "assistant",
						},
						"assistantMessageEvent": map[string]any{
							"type":  "text_delta",
							"delta": "Hello ",
						},
					})
					writeJSON(map[string]any{
						"type": "message_update",
						"message": map[string]any{
							"role": "assistant",
						},
						"assistantMessageEvent": map[string]any{
							"type":  "text_delta",
							"delta": "Aura!",
						},
					})
					// Emit agent_end BEFORE agent_settled to verify PromptAndWait waits for agent_settled.
					writeJSON(map[string]any{"type": "agent_end"})
					time.Sleep(40 * time.Millisecond)
					writeJSON(map[string]any{
						"type": "message_update",
						"message": map[string]any{
							"role": "assistant",
						},
						"assistantMessageEvent": map[string]any{
							"type":  "text_delta",
							"delta": " (settled)",
						},
					})
					writeJSON(map[string]any{"type": "agent_settled"})

				case "steer", "abort", "set_model":
					writeJSON(rpc.Response{
						ID:      id,
						Type:    "response",
						Command: typ,
						Success: true,
					})
				}
			}
		}
		if err != nil {
			os.Exit(0)
		}
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestConfigBuildCLIArgs(t *testing.T) {
	cfg := Config{
		Provider:  "openrouter",
		Model:     "google/gemini-2.5-flash",
		Workspace: "./workspace",
		Skills:    "./skills",
		Tools: ToolPolicy{
			Preset:     tools.PresetSafeReadOnly,
			Allow:      []string{"story_save_draft"},
			Extensions: []string{"./ext/story.ts"},
		},
	}

	args, err := cfg.buildCLIArgs()
	if err != nil {
		t.Fatalf("buildCLIArgs failed: %v", err)
	}

	want := []string{
		"--provider", "openrouter",
		"--model", "google/gemini-2.5-flash",
		"--tools", "find,grep,ls,read,story_save_draft",
		"--no-extensions",
		"-e", "./ext/story.ts",
		"--no-skills",
		"--skill", "./skills",
		"--no-session",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("got args %v, want %v", args, want)
	}
}

func TestNewRejectsUnsafeToolWithoutOptIn(t *testing.T) {
	_, err := New(Config{
		Tools: ToolPolicy{
			Allow: []string{"bash"},
		},
	})
	if !errors.Is(err, tools.ErrUnsafeToolDisallowed) {
		t.Fatalf("expected ErrUnsafeToolDisallowed, got %v", err)
	}
}

func TestAgentPromptAndWaitWaitsForAgentSettled(t *testing.T) {
	agent, err := New(Config{
		BinaryPath: os.Args[0],
		Env:        []string{"GO_WANT_AGENT_HELPER=1"},
		Logger:     discardLogger(),
		rawArgs:    []string{"-test.run=TestHelperAgentProcess"},
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer agent.Close()

	var mu sync.Mutex
	var text strings.Builder
	var toolPhases []string
	settledCount := 0

	agent.OnMessage(func(ev MessageEvent) {
		if ev.Kind == "text_delta" {
			mu.Lock()
			text.WriteString(ev.Delta)
			mu.Unlock()
		}
	})
	agent.OnToolCall(func(ev ToolEvent) {
		mu.Lock()
		toolPhases = append(toolPhases, ev.Phase+":"+ev.ToolName)
		mu.Unlock()
	})
	agent.OnSettled(func(ev SettledEvent) {
		mu.Lock()
		settledCount++
		mu.Unlock()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := agent.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if err := agent.PromptAndWait(ctx, "Say hi"); err != nil {
		t.Fatalf("PromptAndWait failed: %v", err)
	}

	// Verify mid-run controls also round-trip cleanly.
	if err := agent.Steer(ctx, "Make it darker"); err != nil {
		t.Fatalf("Steer failed: %v", err)
	}
	if err := agent.SetModel(ctx, "openrouter", "anthropic/claude-3.7-sonnet"); err != nil {
		t.Fatalf("SetModel failed: %v", err)
	}
	if err := agent.Abort(ctx); err != nil {
		t.Fatalf("Abort failed: %v", err)
	}

	if err := agent.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if got := text.String(); got != "Hello Aura! (settled)" {
		t.Fatalf("expected full text through agent_settled, got %q", got)
	}
	wantTools := []string{"start:read", "end:read"}
	if !slices.Equal(toolPhases, wantTools) {
		t.Fatalf("got tool phases %v, want %v", toolPhases, wantTools)
	}
	if settledCount != 1 {
		t.Fatalf("expected settledCount=1, got %d", settledCount)
	}
}
