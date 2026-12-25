package claudecli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestPrepareProductToolsDeniesRunForNativeRead(t *testing.T) {
	workdir := t.TempDir()
	turn := ports.Turn{
		Workdir:        workdir,
		Home:           filepath.Join(workdir, "home"),
		CredentialHome: "/run/threads-provider-credentials/lease-fixture",
		MCPAddress:     "http://127.0.0.1:18765/mcp",
		MCPToken:       "synthetic-token",
		NativeTools:    true,
	}
	cleanup, err := prepareProductTools(&turn, false)
	if err != nil {
		t.Fatalf("prepare product tools: %v", err)
	}
	defer cleanup()

	raw, err := os.ReadFile(turn.NativeSettingsFile)
	if err != nil {
		t.Fatalf("read generated native settings: %v", err)
	}
	var settings struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
		Sandbox struct {
			Filesystem struct {
				DenyRead []string `json:"denyRead"`
			} `json:"filesystem"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("decode generated native settings: %v", err)
	}
	if !slices.Contains(settings.Permissions.Deny, "Read(//run/**)") {
		t.Fatalf("native tool permission deny does not include /run: %v", settings.Permissions.Deny)
	}
	if !slices.Contains(settings.Sandbox.Filesystem.DenyRead, "/run") {
		t.Fatalf("native sandbox denyRead does not include /run: %v", settings.Sandbox.Filesystem.DenyRead)
	}
}

func TestNativeSandboxMountpointLifecycle(t *testing.T) {
	t.Run("absent targets are private correct types and retained for owner teardown", func(t *testing.T) {
		work := t.TempDir()
		cleanup, err := prepareNativeSandboxMountpoint(work)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".git", ".gitconfig", ".gitmodules", ".bashrc", ".bash_profile", ".zshrc", ".zprofile", ".profile", ".ripgreprc", ".mcp.json", "scripts", ".github", ".vscode", ".idea", ".claude", ".claude/commands", ".claude/agents"} {
			info, err := os.Lstat(filepath.Join(work, name))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains([]string{"scripts", ".github", ".vscode", ".idea", ".claude", ".claude/commands", ".claude/agents"}, name) {
				if !info.Mode().IsRegular() || info.Size() != 0 || info.Mode().Perm() != 0o600 {
					t.Fatalf("wrong Git placeholder: %v", info)
				}
			} else if !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("wrong directory placeholder: %v", info)
			}
		}
		cleanup()
		cleanup()
		for _, name := range []string{".git", ".gitconfig", ".gitmodules", ".bashrc", ".bash_profile", ".zshrc", ".zprofile", ".profile", ".ripgreprc", ".mcp.json", "scripts", ".github", ".vscode", ".idea", ".claude", ".claude/commands", ".claude/agents"} {
			if _, err := os.Lstat(filepath.Join(work, name)); err != nil {
				t.Fatalf("placeholder removed before owner teardown: %s, %v", name, err)
			}
		}
	})
	for _, name := range []string{".git", ".gitconfig", ".gitmodules", ".bashrc", ".bash_profile", ".zshrc", ".zprofile", ".profile", ".ripgreprc", ".mcp.json", "scripts", ".github", ".vscode", ".idea", ".claude", ".claude/commands", ".claude/agents"} {
		for _, directory := range []bool{false, true} {
			if name == ".claude" && !directory {
				continue
			}
			t.Run(fmt.Sprintf("preserve %s directory=%v", name, directory), func(t *testing.T) {
				work := t.TempDir()
				path := filepath.Join(work, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				content := path
				if directory {
					if err := os.Mkdir(path, 0o750); err != nil {
						t.Fatal(err)
					}
					content = filepath.Join(path, "retained")
				}
				original := []byte("legitimate existing material\n")
				if err := os.WriteFile(content, original, 0o640); err != nil {
					t.Fatal(err)
				}
				before, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				cleanup, err := prepareNativeSandboxMountpoint(work)
				if err != nil {
					t.Fatal(err)
				}
				cleanup()
				after, err := os.Lstat(path)
				if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
					t.Fatalf("existing identity/mode changed: %v", err)
				}
				got, err := os.ReadFile(content)
				if err != nil || string(got) != string(original) {
					t.Fatalf("existing contents changed: %q, %v", got, err)
				}
			})
		}
		t.Run("reject symlink "+name+" and retain earlier placeholders for owner teardown", func(t *testing.T) {
			work, target := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Dir(filepath.Join(work, name)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(work, name)); err != nil {
				t.Fatal(err)
			}
			if cleanup, err := prepareNativeSandboxMountpoint(work); err == nil || cleanup != nil {
				t.Fatal("symlink accepted")
			}
			entries, err := os.ReadDir(target)
			if err != nil || len(entries) != 0 {
				t.Fatalf("symlink target changed: %v", err)
			}
			info, err := os.Lstat(filepath.Join(work, name))
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("rejected path changed: %v", err)
			}
			if name != ".git" {
				info, err := os.Lstat(filepath.Join(work, ".git"))
				if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
					t.Fatalf("earlier placeholder not retained for owner teardown: %v", err)
				}
			}
		})
		t.Run("replacement "+name+" survives cleanup", func(t *testing.T) {
			work := t.TempDir()
			cleanup, err := prepareNativeSandboxMountpoint(work)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(work, name)
			if err := os.Rename(path, path+"-original"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte{}, 0o600); err != nil {
				t.Fatal(err)
			}
			cleanup()
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("replacement removed: %v", err)
			}
		})
	}
	t.Run("mutated file and nonempty directory are retained", func(t *testing.T) {
		work := t.TempDir()
		cleanup, err := prepareNativeSandboxMountpoint(work)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{filepath.Join(work, ".git"), filepath.Join(work, ".gitconfig"), filepath.Join(work, "scripts", "retained")} {
			if err := os.WriteFile(path, []byte("retained"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cleanup()
		for _, path := range []string{filepath.Join(work, ".git"), filepath.Join(work, ".gitconfig"), filepath.Join(work, "scripts", "retained")} {
			if got, err := os.ReadFile(path); err != nil || string(got) != "retained" {
				t.Fatalf("mutated target cleared: %q %v", got, err)
			}
		}
	})
	t.Run("mode-changed placeholder is retained", func(t *testing.T) {
		work := t.TempDir()
		cleanup, err := prepareNativeSandboxMountpoint(work)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(work, ".git")
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
		cleanup()
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("mode-changed target removed: %v", err)
		}
	})
	t.Run("special type is rejected", func(t *testing.T) {
		work := t.TempDir()
		path := filepath.Join(work, "scripts")
		if err := unix.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if cleanup, err := prepareNativeSandboxMountpoint(work); err == nil || cleanup != nil {
			t.Fatal("FIFO accepted")
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("FIFO changed: %v", err)
		}
		if info, err := os.Lstat(filepath.Join(work, ".git")); err != nil || !info.Mode().IsRegular() {
			t.Fatal("earlier Git placeholder must remain for owner teardown")
		}
	})
}

func TestPrepareProductToolsMountpointOwnership(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("native=%v", native), func(t *testing.T) {
			work := t.TempDir()
			turn := ports.Turn{Workdir: work, NativeTools: native}
			cleanup, err := prepareProductTools(&turn, false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = os.Lstat(filepath.Join(work, ".git"))
			if native && err != nil || !native && !os.IsNotExist(err) {
				t.Fatalf("native preparation mismatch: %v", err)
			}
			cleanup()
			entries, err := os.ReadDir(work)
			want := 0
			if native {
				want = 15
			}
			if err != nil || len(entries) != want {
				t.Fatalf("adapter must remove configs, retain placeholders for workspace owner: %v %v", entries, err)
			}
		})
	}
}

func TestNativeSandboxMountpointRejectsInvalidParentAndProtectedSpecialTypes(t *testing.T) {
	for _, name := range []string{".claude", ".gitconfig", ".bashrc", ".claude/commands", ".claude/agents"} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			path := filepath.Join(work, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if cleanup, err := prepareNativeSandboxMountpoint(work); err == nil || cleanup != nil {
				t.Fatal("special target accepted")
			}
			if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
				t.Fatal("special target changed")
			}
		})
	}
	work := t.TempDir()
	path := filepath.Join(work, ".claude")
	if err := os.WriteFile(path, []byte("preserved parent file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cleanup, err := prepareNativeSandboxMountpoint(work); err == nil || cleanup != nil {
		t.Fatal("regular parent cannot hold protected children")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "preserved parent file" {
		t.Fatal("rejected parent modified")
	}
}

// TestNativeSandboxMountpointAcceptsSetgidWorkspace: a workspace of the
// session layout carries setgid, which its new placeholder directories inherit.
func TestNativeSandboxMountpointAcceptsSetgidWorkspace(t *testing.T) {
	t.Parallel()
	work := filepath.Join(t.TempDir(), "session")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	setgidDir(t, work)
	cleanup, err := prepareNativeSandboxMountpoint(work)
	if err != nil {
		t.Fatalf("setgid workspace refused: %v", err)
	}
	defer cleanup()
	info, err := os.Lstat(filepath.Join(work, ".claude"))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("setgid placeholder directory wrong: %v", err)
	}
}

// setgidDir gives dir the setgid bit through its effective group, which its owner
// may set; the test is skipped where the bit does not stick.
func setgidDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chown(dir, -1, os.Getegid()); err != nil {
		t.Skipf("effective group not settable: %v", err)
	}
	if err := os.Chmod(dir, os.ModeSetgid|0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode()&os.ModeSetgid == 0 {
		t.Skip("setgid bit not set on this host")
	}
}

// TestMountpointModeIgnoresOnlySetgid: the placeholder check accepts the setgid
// bit of a session directory and still refuses group or other write.
func TestMountpointModeIgnoresOnlySetgid(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "session")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	setgidDir(t, dir)
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := mountpointMode(info); got != os.ModeDir|0o700 {
		t.Fatalf("setgid directory mode %v is not the placeholder mode", got)
	}
	if err := os.Chmod(dir, os.ModeSetgid|0o770); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || mountpointMode(info) == os.ModeDir|0o700 {
		t.Fatal("group-writable setgid directory accepted as a placeholder")
	}
	file := filepath.Join(t.TempDir(), ".git")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, os.ModeSetgid|0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(file); err != nil {
		t.Fatal(err)
	} else if info.Mode()&os.ModeSetgid != 0 && mountpointMode(info) == 0o600 {
		t.Fatal("setgid regular file accepted as a placeholder")
	}
}
