package worksession

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mcpTokenTestKey = "0123456789abcdef0123456789abcdef"

func mcpTokenTestRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("resolve temporary root: %v", err)
	}
	tmux := filepath.Join(root, "tmux")
	briefs := filepath.Join(tmux, "briefs")
	if err := os.Mkdir(tmux, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(briefs, 0o700); err != nil {
		t.Fatal(err)
	}
	return briefs
}

func TestWorkSessionToolTokenIsConsumedOnceFromPrivateBriefs(t *testing.T) {
	briefs := mcpTokenTestRoot(t)
	token := strings.Repeat("1", 64)
	path, err := writeToolToken(briefs, mcpTokenTestKey, token)
	if err != nil {
		t.Fatalf("write synthetic MCP token: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("payload mode = %v, err=%v; want 0600", info, err)
	}
	got, err := consumeToolToken(path)
	if err != nil || got != token {
		t.Fatalf("consume synthetic token = matching:%v err:%v", got == token, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("consumed token payload remains: %v", err)
	}
	if _, err := consumeToolToken(path); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second consumption = %v, want ErrInvalid", err)
	}
}

func TestWorkSessionToolTokenRejectsUnsafePayloadFiles(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, briefs, path string)
	}{
		{
			name: "symlink",
			setup: func(t *testing.T, _ string, path string) {
				t.Helper()
				target := filepath.Join(t.TempDir(), "payload")
				if err := os.WriteFile(target, []byte(`{"BREANS_TOOL_TOKEN":"`+strings.Repeat("2", 64)+`"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "hardlink",
			setup: func(t *testing.T, briefs, path string) {
				t.Helper()
				target := filepath.Join(briefs, "other-name")
				if err := os.WriteFile(target, []byte(`{"BREANS_TOOL_TOKEN":"`+strings.Repeat("2", 64)+`"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(target, path); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "permissive-mode",
			setup: func(t *testing.T, _ string, path string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(`{"BREANS_TOOL_TOKEN":"`+strings.Repeat("2", 64)+`"}`), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "oversized",
			setup: func(t *testing.T, _ string, path string) {
				t.Helper()
				raw := `{"BREANS_TOOL_TOKEN":"` + strings.Repeat("2", 64) + `","padding":"` + strings.Repeat("x", 300) + `"}`
				if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "extra-field",
			setup: func(t *testing.T, _ string, path string) {
				t.Helper()
				raw := `{"BREANS_TOOL_TOKEN":"` + strings.Repeat("2", 64) + `","extra":"refuse"}`
				if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "invalid-token",
			setup: func(t *testing.T, _ string, path string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(`{"BREANS_TOOL_TOKEN":"not-a-token"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "briefs-directory-mode",
			setup: func(t *testing.T, briefs, _ string) {
				t.Helper()
				if err := os.Chmod(briefs, 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			briefs := mcpTokenTestRoot(t)
			path := filepath.Join(briefs, mcpTokenTestKey+toolTokenSuffix)
			test.setup(t, briefs, path)
			if _, err := consumeToolToken(path); !errors.Is(err, ErrInvalid) {
				t.Fatalf("unsafe payload accepted: %v", err)
			}
		})
	}
}
