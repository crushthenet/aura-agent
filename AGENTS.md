# AGENTS.md — `github.com/crushthenet/aura-agent`

This repository is a **public, reusable Go module** wrapping `@earendil-works/pi-coding-agent` (`pi --mode rpc`) so Aura desktop (Wails v3), web (Dokku), and CLI apps can embed stateful, multi-step AI agents with clean Go ergonomics.

---

## Core Rules

1. **Public Repo Hygiene:**
   * **Never** commit secrets, API keys, `.env` files, personal domains/IPs, or app-specific business logic.
   * Keep `.env` and `.env.*` (except `.env.example`) ignored in `.gitignore`.
2. **Dependency-Light Philosophy:**
   * Keep the core packages (`auraagent`, `rpc`, `tools`) on the Go standard library (`os/exec`, `bufio`, `encoding/json`, `log/slog`, `path/filepath`).
3. **Separation of Concerns:**
   * `aura-ai` handles stateless LLM calls, batching, benchmarking, and cost/speed telemetry.
   * `aura-agent` handles stateful, multi-step agentic loops (sessions, skills, tools, mid-run steering) over Pi's JSONL RPC subprocess.
4. **Verification Gate:**
   * After any code change, verify that `go vet ./...`, `go build ./...`, and `go test -race -count=1 ./...` all pass.

---

## Critical Pi RPC Guardrails (`rpc/`)

1. **Never use `bufio.Scanner`:** Pi's JSONL lines can exceed 64KB on large tool outputs. Always read `stdout` (and `stderr`) with `bufio.Reader.ReadBytes('\n')`, trimming trailing `\r\n`.
2. **Correlate Commands by `id`:** Stamp every outgoing RPC command with a unique monotonically increasing `id` (`req-1`, `req-2`, ...) and route incoming `response` records back to the waiting caller via a mutex-protected `map[string]chan Response`. Unblock all pending waiters when `stdout` closes or errors.
3. **Wait for `agent_settled`, NOT `agent_end`:** `PromptAndWait` and any idle-state tracking must wait strictly for `agent_settled`, because retries, compaction, or queued follow-ups can fire after `agent_end`. Register the settled waiter *before* sending `prompt` to avoid races.
4. **Drain `stdout` and `stderr` Continuously:** Spawn dedicated goroutines for both pipes immediately on `Start(ctx)`. Forward `stderr` lines to `slog` so the OS pipe buffer never fills and stalls Pi.
5. **Never Hang on `extension_ui_request`:** Blocking dialog methods (`select`, `confirm`, `input`, `editor`) must be answered with `extension_ui_response`. If no `OnUIRequest` handler is registered—or if the handler returns an error or panics—`rpc.UIBridge` must automatically reply with `{"type":"extension_ui_response","id":"...","cancelled":true}`. Run custom UI handlers in a goroutine so slow user dialogs never stall the `stdout` read loop.
6. **Graceful Shutdown in `Close()`:** Close `stdin` first so Pi can flush and exit cleanly, wait up to `ShutdownTimeout`, then escalate to `SIGINT`, and finally `SIGKILL` only as a last resort.

---

## Security & Tool Locking Rules (`tools/`)

1. **Default-Deny / Allowlist-Only:** If `Config.Tools` is empty, default to `tools.SafeReadOnly()` (`find`, `grep`, `ls`, `read`)—or `tools.PresetNone` (`--no-tools`) if `DisableDefaultTools: true`.
2. **Block Unsafe Built-ins by Default:** `bash`, `write`, and `edit` are rejected by `Policy.Resolve()` unless the caller explicitly sets `AllowUnsafeBuiltins: true`.
3. **Disable Silent Auto-Discovery:** Always pass `--no-extensions` and `--no-skills` to Pi, adding only explicitly configured `-e <path>` and `--skill <path>` flags.
4. **Workspace Path Jail:** Use `tools.ValidatePath(workspace, target)` (or `agent.ValidateWorkspacePath(target)`) for any Go-side file access; it resolves symlinks (including on the deepest existing ancestor for non-existent target files) and rejects any path escaping `Workspace`.

---

## Package Layout

* **Root (`auraagent`)**: Public `Agent` lifecycle (`agent.go`), `Config` (`config.go`), and typed events (`events.go`).
* **`rpc`**: Subprocess `Transport` (`transport.go`), JSONL `Client` with `id` correlation (`protocol.go`), and `UIBridge` (`ui_bridge.go`).
* **`tools`**: Allowlist `Policy` + CLI flag builder + `ValidatePath` (`policy.go`) and safe presets (`safeset.go`).
* **`cmd/playground`**: Local CLI sandbox for manual testing; downstream apps never import it.
