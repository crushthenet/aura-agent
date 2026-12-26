package auraagent

import (
	"log/slog"
	"strings"
	"time"

	"github.com/crushthenet/aura-agent/tools"
)

// ToolPolicy aliases tools.Policy for convenient downstream configuration.
type ToolPolicy = tools.Policy

// Config configures an Aura Agent instance backed by `pi --mode rpc`.
type Config struct {
	// Provider is the LLM provider name (e.g., "openrouter", "anthropic", "google").
	Provider string

	// Model is the model identifier (e.g., "google/gemini-2.5-flash").
	Model string

	// Workspace is the working directory for the Pi subprocess and the root
	// directory enforced by ValidateWorkspacePath.
	Workspace string

	// Skills is an optional skill file or directory loaded via --skill.
	Skills string

	// SkillPaths specifies additional skill files or directories loaded via --skill.
	SkillPaths []string

	// Tools controls the allowlist-only tool policy. If left zero-valued,
	// defaults to tools.SafeReadOnly() (or PresetNone if DisableDefaultTools is true).
	Tools ToolPolicy

	// DisableDefaultTools disables the default SafeReadOnly toolset when Tools
	// has no Preset or Allow entries.
	DisableDefaultTools bool

	// CustomTools is a convenience list of additional allowlisted tool names
	// merged into Tools.Allow.
	CustomTools []string

	// Extensions is a convenience list of Pi extension paths (-e) merged into
	// Tools.Extensions.
	Extensions []string

	// SessionDir enables persistent Pi sessions in the given directory.
	// When empty, Pi runs in ephemeral mode (--no-session).
	SessionDir string

	// SystemPrompt overrides the default Pi system prompt when non-empty.
	SystemPrompt string

	// ThinkingLevel sets Pi's thinking level (e.g., "off", "minimal", "low", "medium", "high").
	ThinkingLevel string

	// BinaryPath overrides the Pi CLI executable path. Defaults to "pi".
	BinaryPath string

	// Env holds extra "KEY=VALUE" environment variables appended to os.Environ().
	Env []string

	// Logger receives subprocess stderr and internal diagnostics.
	// Defaults to slog.Default().
	Logger *slog.Logger

	// ShutdownTimeout controls how long Close waits after closing stdin before
	// escalating to SIGINT/SIGKILL. Defaults to 3s.
	ShutdownTimeout time.Duration

	// rawArgs is reserved for internal testing with mock subprocesses.
	rawArgs []string
}

func (c Config) effectivePolicy() tools.Policy {
	p := c.Tools
	if c.DisableDefaultTools {
		p.DisableDefaultTools = true
	}
	if len(c.CustomTools) > 0 {
		p = p.WithAllow(c.CustomTools...)
	}
	if len(c.Extensions) > 0 {
		p = p.WithExtensions(c.Extensions...)
	}
	return p
}

func (c Config) buildCLIArgs() ([]string, error) {
	toolArgs, err := c.effectivePolicy().CLIArgs()
	if err != nil {
		return nil, err
	}

	var args []string
	if v := strings.TrimSpace(c.Provider); v != "" {
		args = append(args, "--provider", v)
	}
	if v := strings.TrimSpace(c.Model); v != "" {
		args = append(args, "--model", v)
	}

	args = append(args, toolArgs...)

	// Disable automatic skill discovery so only explicitly configured skills load.
	args = append(args, "--no-skills")
	if v := strings.TrimSpace(c.Skills); v != "" {
		args = append(args, "--skill", v)
	}
	for _, s := range c.SkillPaths {
		if v := strings.TrimSpace(s); v != "" {
			args = append(args, "--skill", v)
		}
	}

	if v := strings.TrimSpace(c.SessionDir); v != "" {
		args = append(args, "--session-dir", v)
	} else {
		args = append(args, "--no-session")
	}

	if v := strings.TrimSpace(c.SystemPrompt); v != "" {
		args = append(args, "--system-prompt", v)
	}
	if v := strings.TrimSpace(c.ThinkingLevel); v != "" {
		args = append(args, "--thinking", v)
	}

	return args, nil
}
