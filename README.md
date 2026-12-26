# aura-agent

A lightweight, standard-library Go module wrapping [`@earendil-works/pi-coding-agent`](https://www.npmjs.com/package/@earendil-works/pi-coding-agent) (`pi --mode rpc`) so Aura desktop (Wails v3), web (Dokku), and CLI apps can embed stateful, multi-step AI agents with clean Go ergonomics and locked-down tool policies.

## Features

- **Locked down by default:** Boots with allowlist-only read-only tools (`find`, `grep`, `ls`, `read`) via `tools.SafeReadOnly()` (or `--no-tools` via `tools.None()`). Unsafe built-ins (`bash`, `write`, `edit`) are blocked unless explicitly opted in.
- **No silent auto-discovery:** Always passes `--no-extensions` and `--no-skills`, loading only explicitly configured extensions (`-e`) and skills (`--skill`).
- **Safe RPC transport:** Continuous `bufio.Reader.ReadBytes('\n')` JSONL streaming (no 64KB `bufio.Scanner` limits), monotonic command `id` correlation, `slog`-backed `stderr` draining, `agent_settled` synchronization, automatic cancellation of unhandled `extension_ui_request` dialogs, and graceful shutdown (`stdin` close → `SIGINT` → `SIGKILL`).
- **Zero external dependencies:** Built solely on the Go standard library.

## Prerequisites

Install Pi (`@earendil-works/pi-coding-agent`) so `pi` is available on `PATH` (or set `Config.BinaryPath`):

```bash
npm install -g @earendil-works/pi-coding-agent
```

## Install

```bash
go get github.com/crushthenet/aura-agent
```

## Quick Start

```go
agent, err := auraagent.New(auraagent.Config{
	Provider:  "openrouter",
	Model:     "xiaomi/mimo-v2.6-flash",
	Workspace: "./workspace",
	Tools:     tools.SafeReadOnly(),
})
if err != nil {
	return err
}
defer agent.Close()

agent.OnMessage(func(ev auraagent.MessageEvent) {
	if ev.Kind == "text_delta" {
		fmt.Print(ev.Delta)
	}
})

agent.OnToolCall(func(ev auraagent.ToolEvent) {
	fmt.Fprintf(os.Stderr, "[tool] %s %s\n", ev.Phase, ev.ToolName)
})

if err := agent.Start(ctx); err != nil {
	return err
}

if err := agent.PromptAndWait(ctx, "Summarize the files in this workspace."); err != nil {
	return err
}
```

## Local Playground

```bash
OPENROUTER_API_KEY="your-key" go run ./cmd/playground "List the Go files in this workspace."
```

Optional environment variables: `AURA_PROVIDER` (default `openrouter`), `AURA_MODEL` (default `xiaomi/mimo-v2.6-flash`), `AURA_WORKSPACE` (default `.`), `AURA_SKILLS`, `PI_BINARY` (default `pi`).

## Documentation

- [CONSUMER.md](CONSUMER.md) — Public API reference and Wails v3 / Dokku SSE wiring examples.
- [AGENTS.md](AGENTS.md) — Internal RPC guardrails, security rules, and verification gate.
