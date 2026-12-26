# CONSUMER.md — `github.com/crushthenet/aura-agent`

Slim public API reference for embedding stateful Pi agents (`@earendil-works/pi-coding-agent`) in Aura desktop (Wails v3), web (Dokku), and CLI apps.

---

## Install & Prerequisites

```bash
go get github.com/crushthenet/aura-agent
```

The host environment must have `pi` (`@earendil-works/pi-coding-agent`) available on `PATH`, or configured via `Config.BinaryPath`.

---

## Public API Summary

### `Config` & `ToolPolicy`

```go
agent, err := auraagent.New(auraagent.Config{
    Provider:      "openrouter",
    Model:         "google/gemini-2.5-flash",
    Workspace:     "./workspace",
    Skills:        "./skills",      // optional; auto-discovery is disabled by default
    SessionDir:    "",              // empty = ephemeral (--no-session)
    SystemPrompt:  "",              // optional override
    ThinkingLevel: "",              // optional: off, minimal, low, medium, high
    BinaryPath:    "pi",            // optional; defaults to "pi"
    Env:           []string{"OPENROUTER_API_KEY=..."},
    Logger:        slog.Default(),
    Tools: auraagent.ToolPolicy{
        Preset:     tools.PresetSafeReadOnly, // find, grep, ls, read (default)
        Allow:      []string{"story_save_draft", "story_list_characters"},
        Extensions: []string{"./extensions/story.ts"},
    },
})
```

**Tool Presets (`github.com/crushthenet/aura-agent/tools`):**
* `tools.SafeReadOnly()` — `find`, `grep`, `ls`, `read` (default when `Tools` is empty).
* `tools.None()` — `--no-tools` (or set `DisableDefaultTools: true`).
* `tools.SafeReadOnly().WithAllow("my_tool").WithExtensions("./ext.ts")` — fluent builder.
* `bash`, `write`, and `edit` are blocked unless `ToolPolicy.AllowUnsafeBuiltins = true`.
* `tools.ValidatePath(workspace, target)` / `agent.ValidateWorkspacePath(target)` — symlink-aware path-jail check.

### `Agent` Methods

* `New(cfg Config) (*Agent, error)` — validates policy and prepares the transport.
* `Start(ctx context.Context) error` — spawns `pi --mode rpc` and begins draining stdout/stderr.
* `Prompt(ctx context.Context, text string) error` — sends a non-blocking prompt.
* `PromptAndWait(ctx context.Context, text string) error` — sends a prompt and blocks until `agent_settled`.
* `Steer(ctx context.Context, text string) error` — injects a mid-run steering message.
* `Abort(ctx context.Context) error` — halts the active run or tool call.
* `SetModel(ctx context.Context, provider, model string) error` — switches provider/model mid-session.
* `Close() error` — graceful shutdown (closes stdin -> waits -> `SIGINT` -> `SIGKILL`).

### Event Handlers

All callbacks execute synchronously in arrival order on a dedicated dispatch goroutine:
* `OnMessage(func(ev auraagent.MessageEvent))` — streamed deltas (`ev.Kind == "text_delta"`, `ev.Delta`).
* `OnToolCall(func(ev auraagent.ToolEvent))` — tool lifecycle (`ev.Phase`: `"start"`, `"update"`, `"end"`, `ev.ToolName`, `ev.IsError`).
* `OnSettled(func(ev auraagent.SettledEvent))` — fired on `agent_settled`.
* `OnError(func(err error))` — fired on Pi error events.
* `OnUIRequest(func(ctx context.Context, req auraagent.UIRequestEvent) (auraagent.UIResponse, error))` — handles `extension_ui_request`; unhandled dialogs auto-cancel safely.

---

## Wiring Examples

### Wails v3 Desktop App (with `aura-core/wailskit`)

```go
agent, err := auraagent.New(auraagent.Config{
    Provider:  "openrouter",
    Model:     "google/gemini-2.5-flash",
    Workspace: workspaceDir,
    Logger:    baseApp.Logger(),
    Tools:     tools.SafeReadOnly().WithAllow("notes_save").WithExtensions("./ext/notes.ts"),
})
if err != nil {
    return err
}

agent.OnMessage(func(ev auraagent.MessageEvent) {
    if ev.Kind == "text_delta" {
        emitter.Emit("agent:delta", ev.Delta)
    }
})
agent.OnToolCall(func(ev auraagent.ToolEvent) {
    emitter.Emit("agent:tool", map[string]any{
        "phase": ev.Phase,
        "tool":  ev.ToolName,
        "error": ev.IsError,
    })
})
agent.OnSettled(func(auraagent.SettledEvent) {
    emitter.Emit("agent:settled", nil)
})

if err := agent.Start(ctx); err != nil {
    return err
}
defer agent.Close()
```

### Dokku Web App (SSE Streaming Handler)

```go
func handleStreamPrompt(w http.ResponseWriter, r *http.Request) {
    flusher, ok := w.(http.Flusher)
    if !ok {
        http.Error(w, "streaming unsupported", http.StatusInternalServerError)
        return
    }

    w.Header().Set("Content-Type", "text/event-stream")
    w.Header().Set("Cache-Control", "no-cache")
    w.Header().Set("Connection", "keep-alive")

    agent, err := auraagent.New(auraagent.Config{
        Provider:  "openrouter",
        Model:     "google/gemini-2.5-flash",
        Workspace: "/app/workspace",
        Tools:     tools.SafeReadOnly(),
    })
    if err != nil {
        http.Error(w, err.Error(), http.StatusInternalServerError)
        return
    }
    defer agent.Close()

    agent.OnMessage(func(ev auraagent.MessageEvent) {
        if ev.Kind == "text_delta" && ev.Delta != "" {
            fmt.Fprintf(w, "data: %s\n\n", ev.Delta)
            flusher.Flush()
        }
    })

    if err := agent.Start(r.Context()); err != nil {
        return
    }
    _ = agent.PromptAndWait(r.Context(), r.URL.Query().Get("q"))
}
```
