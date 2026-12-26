package tools

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPolicyDefaultsToSafeReadOnly(t *testing.T) {
	var p Policy
	resolved, err := p.Resolve()
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	want := []string{"find", "grep", "ls", "read"}
	if !slices.Equal(resolved, want) {
		t.Fatalf("got %v, want %v", resolved, want)
	}

	args, err := p.CLIArgs()
	if err != nil {
		t.Fatalf("CLIArgs failed: %v", err)
	}
	wantArgs := []string{"--tools", "find,grep,ls,read", "--no-extensions"}
	if !slices.Equal(args, wantArgs) {
		t.Fatalf("got args %v, want %v", args, wantArgs)
	}
}

func TestPolicyDisableDefaultToolsAndPresetNone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy Policy
	}{
		{name: "None()", policy: None()},
		{name: "DisableDefaultTools", policy: Policy{DisableDefaultTools: true}},
		{name: "PresetNone", policy: Policy{Preset: PresetNone}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := tc.policy.CLIArgs()
			if err != nil {
				t.Fatalf("CLIArgs failed: %v", err)
			}
			want := []string{"--no-tools", "--no-extensions"}
			if !slices.Equal(args, want) {
				t.Fatalf("got %v, want %v", args, want)
			}
		})
	}
}

func TestPolicyCustomToolsAndExtensions(t *testing.T) {
	p := SafeReadOnly().
		WithAllow("story_save_draft", "story_list_characters").
		WithExtensions("./ext/story.ts")

	args, err := p.CLIArgs()
	if err != nil {
		t.Fatalf("CLIArgs failed: %v", err)
	}
	want := []string{
		"--tools", "find,grep,ls,read,story_list_characters,story_save_draft",
		"--no-extensions",
		"-e", "./ext/story.ts",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("got %v, want %v", args, want)
	}
}

func TestPolicyBlocksUnsafeBuiltinsUnlessOptedIn(t *testing.T) {
	for _, toolName := range []string{"bash", "write", "edit"} {
		p := SafeReadOnly().WithAllow(toolName)
		if _, err := p.Resolve(); !errors.Is(err, ErrUnsafeToolDisallowed) {
			t.Fatalf("expected ErrUnsafeToolDisallowed for %q, got %v", toolName, err)
		}

		p.AllowUnsafeBuiltins = true
		resolved, err := p.Resolve()
		if err != nil {
			t.Fatalf("expected %q to succeed when AllowUnsafeBuiltins=true, got %v", toolName, err)
		}
		if !slices.Contains(resolved, toolName) {
			t.Fatalf("expected %q in resolved tools %v", toolName, resolved)
		}
	}
}

func TestValidatePath(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	insideFile := filepath.Join(ws, "sub", "note.txt")
	if err := os.WriteFile(insideFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Symlink inside workspace pointing outside.
	escapeLink := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}

	// Valid existing file (relative).
	got, err := ValidatePath(ws, "sub/note.txt")
	if err != nil {
		t.Fatalf("expected valid relative path, got %v", err)
	}
	if got != insideFile {
		t.Fatalf("got %q, want %q", got, insideFile)
	}

	// Valid non-existent file inside workspace.
	if _, err := ValidatePath(ws, "sub/new-draft.md"); err != nil {
		t.Fatalf("expected valid non-existent path inside workspace, got %v", err)
	}

	// Traversal attack via ..
	if _, err := ValidatePath(ws, "../outside/secret.txt"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected ErrPathOutsideWorkspace for traversal, got %v", err)
	}

	// Symlink escape to existing outside file.
	if _, err := ValidatePath(ws, "escape/secret.txt"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected ErrPathOutsideWorkspace for symlink escape, got %v", err)
	}

	// Symlink escape to non-existent file through escaped symlinked dir.
	if _, err := ValidatePath(ws, "escape/new.txt"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected ErrPathOutsideWorkspace for non-existent symlink escape, got %v", err)
	}
}
