package tools

// Preset names a curated base set of Pi built-in tools.
type Preset string

const (
	// PresetNone disables all built-in Pi tools (--no-tools).
	PresetNone Preset = "none"

	// PresetSafeReadOnly enables only read-only workspace inspection tools
	// (read, ls, find, grep). It never enables bash, write, or edit.
	PresetSafeReadOnly Preset = "safe_read_only"
)

var (
	safeReadOnlyTools = []string{"find", "grep", "ls", "read"}
	unsafeBuiltins    = map[string]struct{}{
		"bash":  {},
		"edit":  {},
		"write": {},
	}
)

// None returns a Policy that disables all built-in tools.
func None() Policy {
	return Policy{
		Preset:              PresetNone,
		DisableDefaultTools: true,
	}
}

// SafeReadOnly returns the default locked-down Policy allowing only read-only
// workspace inspection tools (find, grep, ls, read).
func SafeReadOnly() Policy {
	return Policy{
		Preset: PresetSafeReadOnly,
	}
}

// WithAllow returns a copy of p with additional allowlisted tool names appended.
func (p Policy) WithAllow(names ...string) Policy {
	out := p.clone()
	out.Allow = append(out.Allow, names...)
	return out
}

// WithExtensions returns a copy of p with additional Pi extension paths appended.
func (p Policy) WithExtensions(paths ...string) Policy {
	out := p.clone()
	out.Extensions = append(out.Extensions, paths...)
	return out
}

// IsUnsafeBuiltin reports whether name is a built-in Pi tool capable of shell
// execution or arbitrary filesystem modification.
func IsUnsafeBuiltin(name string) bool {
	_, ok := unsafeBuiltins[name]
	return ok
}

func (p Policy) clone() Policy {
	out := p
	if len(p.Allow) > 0 {
		out.Allow = append([]string(nil), p.Allow...)
	}
	if len(p.Extensions) > 0 {
		out.Extensions = append([]string(nil), p.Extensions...)
	}
	return out
}
