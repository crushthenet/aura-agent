package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	auraagent "github.com/crushthenet/aura-agent"
	"github.com/crushthenet/aura-agent/tools"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	provider := envOr("AURA_PROVIDER", "openrouter")
	model := envOr("AURA_MODEL", "xiaomi/mimo-v2.6-flash")
	workspace := envOr("AURA_WORKSPACE", ".")
	skills := os.Getenv("AURA_SKILLS")
	binary := envOr("PI_BINARY", "pi")

	prompt := "Summarize the files in this workspace."
	if len(os.Args) > 1 {
		prompt = strings.Join(os.Args[1:], " ")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	agent, err := auraagent.New(auraagent.Config{
		Provider:   provider,
		Model:      model,
		Workspace:  workspace,
		Skills:     skills,
		BinaryPath: binary,
		Logger:     logger,
		Tools:      tools.SafeReadOnly(),
	})
	if err != nil {
		logger.Error("failed to configure agent", "error", err)
		os.Exit(1)
	}
	defer func() {
		if err := agent.Close(); err != nil {
			logger.Warn("agent close error", "error", err)
		}
	}()

	agent.OnMessage(func(ev auraagent.MessageEvent) {
		if ev.Kind == "text_delta" && ev.Delta != "" {
			fmt.Print(ev.Delta)
		}
	})

	agent.OnToolCall(func(ev auraagent.ToolEvent) {
		switch ev.Phase {
		case "start":
			fmt.Fprintf(os.Stderr, "\n[tool] running %s...\n", ev.ToolName)
		case "end":
			if ev.IsError {
				fmt.Fprintf(os.Stderr, "[tool] %s failed\n", ev.ToolName)
			} else {
				fmt.Fprintf(os.Stderr, "[tool] %s done\n", ev.ToolName)
			}
		}
	})

	agent.OnError(func(err error) {
		logger.Error("agent error event", "error", err)
	})

	if err := agent.Start(ctx); err != nil {
		logger.Error("failed to start pi rpc subprocess", "error", err)
		os.Exit(1)
	}

	logger.Info("sending prompt", "provider", provider, "model", model, "workspace", workspace)
	if err := agent.PromptAndWait(ctx, prompt); err != nil {
		if ctx.Err() != nil {
			abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = agent.Abort(abortCtx)
			cancel()
			fmt.Fprintln(os.Stderr, "\ninterrupted")
			return
		}
		logger.Error("prompt failed", "error", err)
		os.Exit(1)
	}

	fmt.Println()
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
