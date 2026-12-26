package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrUnsafeToolDisallowed is returned when a policy requests bash, write, or
// edit without explicitly setting AllowUnsafeBuiltins.
var ErrUnsafeToolDisallowed = errors.New("tools: unsafe built-in tool requires AllowUnsafeBuiltins")

// ErrPathOutsideWorkspace is returned by ValidatePath when a target path
// resolves outside the configured workspace root.
var ErrPathOutsideWorkspace = errors.New("tools: path escapes workspace")

// Policy defines the allowlist-only tool configuration translated into Pi CLI flags.
type Policy struct {
	// Preset selects a base set of built-in tools. If empty and Allow is empty:
	// - DisableDefaultTools == true  -> PresetNone (--no-tools)
	// - DisableDefaultTools == false -> PresetSafeReadOnly (find, grep, ls, read)
	Preset Preset

	// Allow lists additional tool names to allowlist (e.g., custom tools
	// registered by app-specific extensions).
	Allow []string

	// Extensions lists Pi extension files/directories to load explicitly via -e.
	// Auto-discovery of global/project extensions is always disabled (--no-extensions).
	Extensions []string

	// DisableDefaultTools disables the default SafeReadOnly fallback when
	// Preset and Allow are both empty.
	DisableDefaultTools bool

	// AllowUnsafeBuiltins must be set to true to permit "bash", "write", or "edit".
	AllowUnsafeBuiltins bool
}

// IsZero reports whether the Policy has no fields configured.
func (p Policy) IsZero() bool {
	return p.Preset == "" &&
		len(p.Allow) == 0 &&
		len(p.Extensions) == 0 &&
		!p.DisableDefaultTools &&
		!p.AllowUnsafeBuiltins
}

// Resolve validates the policy and returns the sorted, deduplicated list of
// allowlisted tool names. An empty slice indicates --no-tools.
func (p Policy) Resolve() ([]string, error) {
	preset := p.Preset
	if preset == "" {
		if p.DisableDefaultTools || len(p.Allow) > 0 {
			preset = PresetNone
		} else {
			preset = PresetSafeReadOnly
		}
	}

	seen := make(map[string]struct{})
	addTool := func(name string) error {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if IsUnsafeBuiltin(name) && !p.AllowUnsafeBuiltins {
			return fmt.Errorf("%w: %q", ErrUnsafeToolDisallowed, name)
		}
		seen[name] = struct{}{}
		return nil
	}

	switch preset {
	case PresetNone:
		// No built-in tools.
	case PresetSafeReadOnly:
		for _, t := range safeReadOnlyTools {
			if err := addTool(t); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf("tools: unknown preset %q", preset)
	}

	for _, t := range p.Allow {
		if err := addTool(t); err != nil {
			return nil, err
		}
	}

	resolved := make([]string, 0, len(seen))
	for name := range seen {
		resolved = append(resolved, name)
	}
	slices.Sort(resolved)
	return resolved, nil
}

// CLIArgs translates the Policy into the exact CLI flags expected by Pi.
// It always passes --no-extensions so Pi cannot silently load unmanaged
// global/project extensions, followed by explicit -e flags for Policy.Extensions.
func (p Policy) CLIArgs() ([]string, error) {
	resolved, err := p.Resolve()
	if err != nil {
		return nil, err
	}

	var args []string
	if len(resolved) == 0 {
		args = append(args, "--no-tools")
	} else {
		args = append(args, "--tools", strings.Join(resolved, ","))
	}

	args = append(args, "--no-extensions")
	for _, ext := range p.Extensions {
		ext = strings.TrimSpace(ext)
		if ext != "" {
			args = append(args, "-e", ext)
		}
	}

	return args, nil
}

// ValidatePath verifies that target remains strictly within workspace after
// cleaning relative segments and resolving symlinks (including through the
// deepest existing ancestor when target does not yet exist).
func ValidatePath(workspace, target string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("tools: workspace path is required")
	}
	if strings.TrimSpace(target) == "" {
		return "", errors.New("tools: target path is required")
	}

	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("tools: resolve workspace: %w", err)
	}
	canonicalWorkspace, err := evalSymlinksDeepest(absWorkspace)
	if err != nil {
		return "", fmt.Errorf("tools: resolve workspace symlinks: %w", err)
	}

	candidate := target
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(canonicalWorkspace, candidate)
	}
	absTarget, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("tools: resolve target: %w", err)
	}
	canonicalTarget, err := evalSymlinksDeepest(absTarget)
	if err != nil {
		return "", fmt.Errorf("tools: resolve target symlinks: %w", err)
	}

	rel, err := filepath.Rel(canonicalWorkspace, canonicalTarget)
	if err != nil {
		return "", fmt.Errorf("tools: compare workspace and target: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q", ErrPathOutsideWorkspace, target)
	}

	return canonicalTarget, nil
}

// evalSymlinksDeepest resolves symlinks for path if it exists, or resolves
// symlinks on the deepest existing parent directory and re-appends the
// remaining non-existent suffix.
func evalSymlinksDeepest(path string) (string, error) {
	cleaned := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	var tail []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent

		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			slices.Reverse(tail)
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
}
