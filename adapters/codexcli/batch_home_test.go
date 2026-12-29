package codexcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func fakeBatchLogin(t *testing.T) (owner, login string) {
	t.Helper()
	owner = t.TempDir()
	login = filepath.Join(owner, ".codex")
	if err := os.Mkdir(login, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(login, "auth.json"), []byte("synthetic initial login"), 0o600); err != nil {
		t.Fatal(err)
	}
	return owner, login
}

func TestBatchLoginRefreshRetainsOriginalAndConcurrentAttempt(t *testing.T) {
	t.Parallel()
	owner, login := fakeBatchLogin(t)
	source := filepath.Join(login, "auth.json")
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + owner}
	first, err := prepareBatchHome(t.TempDir(), env)
	if err != nil {
		t.Fatal(err)
	}
	second, err := prepareBatchHome(t.TempDir(), env)
	if err != nil {
		_ = first.close()
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first.path, "auth.json"), []byte("synthetic refreshed login"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(source)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("refresh forked original login inode")
	}
	data, err := os.ReadFile(source)
	if err != nil || string(data) != "synthetic refreshed login" {
		t.Fatal("refresh did not reach original")
	}
	other, err := os.ReadFile(filepath.Join(second.path, "auth.json"))
	if err != nil || string(other) != string(data) {
		t.Fatal("concurrent attempt uses a forked credential")
	}
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("first private home retained")
	}
	if _, err := os.Stat(filepath.Join(second.path, "auth.json")); err != nil {
		t.Fatal("cleanup removed other attempt")
	}
	if err := second.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatal("cleanup removed original login")
	}
}

func TestBatchLoginCleanupUsesHeldDirectoryAndDoesNotFollowLeafLinks(t *testing.T) {
	t.Parallel()
	owner, _ := fakeBatchLogin(t)
	parent := t.TempDir()
	b, err := prepareBatchHome(parent, []string{"HOME=" + owner})
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	marker := filepath.Join(outside, "preserved")
	if err := os.WriteFile(marker, []byte("outside fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(b.path, "outside-link")); err != nil {
		t.Fatal(err)
	}
	moved := b.path + "-moved"
	if err := os.Rename(b.path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, b.path); err != nil {
		t.Fatal(err)
	}
	if err := b.close(); err == nil {
		t.Fatal("replaced parent identity accepted")
	}
	if _, err := os.Lstat(b.path); err != nil {
		t.Fatal("foreign parent replacement removed")
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "outside fixture" {
		t.Fatal("cleanup traversed outside")
	}
	entries, err := os.ReadDir(moved)
	if err != nil || len(entries) != 0 {
		t.Fatal("held original private directory not cleaned")
	}
}

func TestBatchLoginRefusesUnsafeSourceBeforeDispatch(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"catalogue", "profile"} {
		for _, name := range []string{"missing", "public", "symlink", "directory", "unsafe-parent"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				owner, login := fakeBatchLogin(t)
				file := filepath.Join(login, "auth.json")
				switch name {
				case "missing":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
				case "public":
					if err := os.Chmod(file, 0o644); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Rename(file, file+"-real"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(file+"-real", file); err != nil {
						t.Fatal(err)
					}
				case "directory":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(file, 0o700); err != nil {
						t.Fatal(err)
					}
				case "unsafe-parent":
					if err := os.Chmod(login, 0o777); err != nil {
						t.Fatal(err)
					}
				}
				runner := &batchHomeRunner{t: t}
				home := t.TempDir()
				turn := ports.Turn{Home: home, UserPrompt: "original user"}
				if kind == "catalogue" {
					turn.Tools = "product-read-v1"
				} else {
					turn.ProfileRequired = true
				}
				_, err := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: []string{"HOME=" + owner}}).Run(t.Context(), turn, nil)
				if err == nil || !errors.Is(err, ports.ErrNotStarted) || runner.used {
					t.Fatal("unsafe auth source reached dispatch")
				}
				entries, err := os.ReadDir(home)
				if err != nil || len(entries) != 0 {
					t.Fatal("refusal leaked private directory")
				}
			})
		}
	}
}

type batchHomeRunner struct {
	t          *testing.T
	source     string
	private    string
	used       bool
	resolveErr error
	runErr     error
	owner      string
}

func (r *batchHomeRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, r.resolveErr
}

func (r *batchHomeRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.t.Helper()
	r.used = true
	for _, entry := range p.Env {
		if x, ok := strings.CutPrefix(entry, "CODEX_HOME="); ok {
			r.private = x
		}
	}
	if r.source != "" {
		original, err := os.Stat(r.source)
		if err != nil {
			r.t.Fatal(err)
		}
		linked, err := os.Lstat(filepath.Join(r.private, "auth.json"))
		if err != nil || !os.SameFile(original, linked) || !linked.Mode().IsRegular() || linked.Mode().Perm() != 0o600 {
			r.t.Fatal("private login is not same owned inode")
		}
		if !slices.Contains(p.Env, "HOME="+r.owner) {
			r.t.Fatal("owner HOME changed")
		}
		args := strings.Join(p.Argv, " ")
		for _, path := range []string{r.private, filepath.Dir(r.source)} {
			if !strings.Contains(args, productFilesystemKey(path)+`="deny"`) {
				r.t.Fatal("credential home absent from tool denial")
			}
		}
		for _, name := range []string{"AGENTS.md", "AGENTS.override.md", "config.toml"} {
			if _, err := os.Stat(filepath.Join(r.private, name)); !errors.Is(err, os.ErrNotExist) {
				r.t.Fatal("ambient context copied into batch home")
			}
		}
	}
	if string(p.Stdin) != "original user" {
		r.t.Fatal("user prompt changed")
	}
	return []byte(`{"type":"turn.completed"}`), r.runErr
}

func TestBatchOwnLoginKeepsHomePolicyAndCleansEveryRefusal(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"complete", "resolve-refusal", "run-cancel"} {
		t.Run(name, func(t *testing.T) {
			owner, login := fakeBatchLogin(t)
			if err := os.WriteFile(filepath.Join(login, "AGENTS.md"), []byte("synthetic unrelated instructions"), 0o600); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			r := &batchHomeRunner{t: t, source: filepath.Join(login, "auth.json"), owner: owner}
			switch name {
			case "resolve-refusal":
				r.resolveErr = errors.New("synthetic resolver refusal")
			case "run-cancel":
				r.runErr = context.Canceled
			}
			_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true, Env: []string{"HOME=" + owner, "CODEX_HOME=" + login}}).Run(t.Context(), ports.Turn{Tools: "product-read-v1", Home: home, Workdir: home, UserPrompt: "original user"}, nil)
			if (name == "complete") != (err == nil) {
				t.Fatal("unexpected refusal status")
			}
			entries, readErr := os.ReadDir(home)
			if readErr != nil || len(entries) != 0 {
				t.Fatal("terminal/refusal retained batch home")
			}
			if _, err := os.Stat(r.source); err != nil {
				t.Fatal("cleanup removed owner's auth")
			}
			if _, err := os.Stat(filepath.Join(login, "AGENTS.md")); err != nil {
				t.Fatal("cleanup changed owner's instructions")
			}
		})
	}
}

func TestBatchOwnKeyBypassesSharedLoginBridge(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	r := &batchHomeRunner{t: t}
	_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true, Env: []string{"HOME=/unchanged-owner", "CODEX_HOME=/unavailable-owner"}}).Run(t.Context(), ports.Turn{Home: home, UserPrompt: "original user", ProviderAPIKey: "synthetic-test-key"}, nil)
	if err != nil || r.private != filepath.Join(home, ".codex") {
		t.Fatal("own-key precedence changed")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("own key created login bridge")
	}
}

func TestGenericOwnLoginResumeKeepsNativeHistoryHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	r := &batchHomeRunner{t: t}
	_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true, Env: []string{"HOME=/owner", "CODEX_HOME=/owner/native-history"}}).Run(t.Context(), ports.Turn{Mode: ports.TurnResume, NativeHandle: "existing-native-thread", Home: home, UserPrompt: "original user"}, nil)
	if err != nil || r.private != "/owner/native-history" {
		t.Fatal("generic resume lost original native history home")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("generic resume created a private login bridge")
	}
}

func TestProductResumeRefusesBeforeLoginBridge(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	r := &batchHomeRunner{t: t}
	_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true}).Run(t.Context(), ports.Turn{Tools: "product-read-v1", Mode: ports.TurnResume, Home: home}, nil)
	if !errors.Is(err, ports.ErrNotStarted) || r.used {
		t.Fatal("product resume reached login or native dispatch")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("product resume left a private home")
	}
}

func TestBatchContextControlsPreserveManagedReadAndExactProductTools(t *testing.T) {
	t.Parallel()
	for _, tools := range []string{"", "product-read-v1"} {
		args := Args(ports.Turn{Tools: tools, NativeTools: false, Workdir: "/work", Model: models.TestLuna, UserPrompt: "private prompt"}, "", nil)
		for _, want := range []string{`skills.include_instructions=false`, `features.plugins=false`, `features.recommended_plugins=false`, `project_doc_max_bytes=0`, `--ignore-user-config`, `--ignore-rules`} {
			if slices.Contains(args, want) == false {
				t.Fatal("automatic context control absent")
			}
		}
		if tools == "product-read-v1" {
			for _, want := range []string{`features.goals=false`, `features.image_generation=false`, `features.code_mode={enabled=false,direct_only_tool_namespaces=["mcp__breans"]}`, `mcp_servers.breans.enabled_tools=["list_resources","read_message","read_attachment","transcribe_audio","rich_check"]`, `mcp_servers.breans.required=true`, `permissions.breans.network.enabled=false`, `features.shell_tool=false`, `features.unified_exec=false`, `features.view_image=false`, `shell_environment_policy.inherit="none"`} {
				if !slices.Contains(args, want) {
					t.Fatal("product boundary or direct namespace altered")
				}
			}
		} else {
			for _, setting := range []string{`features.goals=false`, `features.image_generation=false`} {
				if slices.Contains(args, setting) {
					t.Fatalf("non-product turn received product-only setting %s", setting)
				}
			}
		}
	}
}

func TestBatchHomeAcceptsSetgidSessionLayoutAndRefusesGroupWritableHome(t *testing.T) {
	t.Parallel()
	owner, _ := fakeBatchLogin(t)
	env := []string{"HOME=" + owner}
	home := filepath.Join(t.TempDir(), "session")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	setgidDir(t, home)
	b, err := prepareBatchHome(home, env)
	if err != nil {
		t.Fatalf("setgid session layout refused: %v", err)
	}
	if err := b.close(); err != nil {
		t.Fatal(err)
	}
	group := filepath.Join(t.TempDir(), "group")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(group, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareBatchHome(group, env); err == nil {
		t.Fatal("group-writable home accepted")
	}
}

// A fresh personal deny-profile turn runs in the same private login home as a catalogue turn (D-92 item 8): the
// owner's global instructions in the source CODEX_HOME are not loaded into its request.
func TestPersonalProfileFreshTurnRunsInPrivateLoginHome(t *testing.T) {
	t.Parallel()
	owner, login := fakeBatchLogin(t)
	if err := os.WriteFile(filepath.Join(login, "AGENTS.md"), []byte("synthetic owner global instructions"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	r := &batchHomeRunner{t: t, source: filepath.Join(login, "auth.json"), owner: owner}
	_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true, Env: []string{"HOME=" + owner, "CODEX_HOME=" + login}}).Run(t.Context(), ports.Turn{Mode: ports.TurnStart, ProfileRequired: true, Home: home, Workdir: home, UserPrompt: "original user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.private == login || filepath.Dir(r.private) != home {
		t.Fatalf("profile turn CODEX_HOME %q, want a private home directly under %q", r.private, home)
	}
	if _, err := os.Stat(filepath.Join(login, "AGENTS.md")); err != nil {
		t.Fatal("cleanup changed owner's instructions")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("finished profile turn retained its private home")
	}
}

// A resumed personal turn keeps the CODEX_HOME that holds its native thread: a private home has no thread to resume.
func TestPersonalProfileResumeKeepsNativeHistoryHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	r := &batchHomeRunner{t: t}
	_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true, Env: []string{"HOME=/owner", "CODEX_HOME=/owner/native-history"}}).Run(t.Context(), ports.Turn{Mode: ports.TurnResume, ProfileRequired: true, NativeHandle: "existing-native-thread", Home: home, UserPrompt: "original user"}, nil)
	if err != nil || r.private != "/owner/native-history" {
		t.Fatal("profile resume lost its native history home")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("profile resume created a private login bridge")
	}
}

// A personal profile turn with the user's own key keeps the key's isolated home, as a catalogue turn does.
func TestPersonalProfileOwnKeyKeepsIsolatedHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	r := &batchHomeRunner{t: t}
	_, err := New(Config{Bin: "codex", Runner: r, OwnLogin: true, Env: []string{"HOME=/unchanged-owner", "CODEX_HOME=/unavailable-owner"}}).Run(t.Context(), ports.Turn{Mode: ports.TurnStart, ProfileRequired: true, Home: home, UserPrompt: "original user", ProviderAPIKey: "synthetic-test-key"}, nil)
	if err != nil || r.private != filepath.Join(home, ".codex") {
		t.Fatal("own-key profile turn left its isolated home")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatal("own-key profile turn created a login bridge")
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
