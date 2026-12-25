package codexcli_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

const batchCatalog = `{"models":[{"slug":"luna","display_name":"Luna","supported_reasoning_levels":[],"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":0,"support_verbosity":false,"truncation_policy":{"mode":"bytes","limit":10000},"experimental_supported_tools":[],"use_responses_lite":false,"base_instructions":"unchanged public metadata"}]}`

type catalogRunner struct {
	t          *testing.T
	path       string
	fail, used bool
	configured bool
}

type defaultCatalogRunner struct {
	t        *testing.T
	want     []byte
	path     string
	used     bool
	fail     bool
	resolve  bool
	checkEnv func([]string)
}

func (r *defaultCatalogRunner) Resolve(string) (ports.Binary, error) {
	if r.resolve {
		return ports.Binary{}, errors.New("synthetic resolve refusal")
	}
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r *defaultCatalogRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.t.Helper()
	r.used = true
	count := 0
	for _, arg := range p.Argv {
		if value, ok := strings.CutPrefix(arg, "model_catalog_json="); ok {
			count++
			var err error
			r.path, err = strconv.Unquote(value)
			if err != nil {
				r.t.Fatal(err)
			}
		}
		if strings.Contains(arg, "\"models\"") {
			r.t.Fatal("public catalog leaked into argv")
		}
	}
	if (r.want != nil && count != 1) || (r.want == nil && count != 0) {
		r.t.Fatal("default or explicit selection differs")
	}
	if r.want != nil {
		data, err := os.ReadFile(r.path)
		if err != nil || string(data) != string(r.want) {
			r.t.Fatal("selected full catalog bytes differ")
		}
		private := filepath.Dir(filepath.Dir(r.path))
		for path, mode := range map[string]os.FileMode{r.path: 0o600, filepath.Dir(r.path): 0o700, private: 0o700} {
			info, err := os.Lstat(path)
			if err != nil || info.Mode().Perm() != mode || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
				r.t.Fatal("private catalog ownership differs")
			}
		}
		if !strings.Contains(strings.Join(p.Argv, " "), strconv.Quote(private)+`="deny"`) {
			r.t.Fatal("private catalog is not denied in the product profile")
		}
	}
	if r.checkEnv != nil {
		r.checkEnv(p.Env)
	}
	if string(p.Stdin) != "original question" {
		r.t.Fatal("catalog default changed user input")
	}
	if r.fail {
		return nil, context.Canceled
	}
	return []byte("{\"type\":\"thread.started\",\"thread_id\":\"t\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}"), nil
}

func fullDefaultCatalog(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../platform/codexcatalogfile/models-rust-v0.161.0.json")
	digest := sha256.Sum256(data)
	if err != nil || len(data) != 423188 || hex.EncodeToString(digest[:]) != "a70fb24ef5853aec885c5db329b9b80d4dc8a6cd70dad74490cb184f2067705f" {
		t.Fatal("registered full public catalog differs")
	}
	return data
}

func TestDefaultLunaCatalogPreservesEachAuthRouteAndCleanup(t *testing.T) {
	t.Parallel()
	for _, auth := range []string{"own login", "shared lease", "own key"} {
		t.Run(auth, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			r := &defaultCatalogRunner{t: t, want: fullDefaultCatalog(t)}
			cfg := codexcli.Config{Runner: r}
			turn := ports.Turn{Mode: ports.TurnStart, Model: models.TestLuna, Tools: "product-read-v1", Home: home, Workdir: t.TempDir(), UserPrompt: "original question"}
			owner := t.TempDir()
			switch auth {
			case "own login":
				cfg.OwnLogin = true
				cfg.Env = []string{"HOME=" + owner}
				login := filepath.Join(owner, ".codex")
				if err := os.Mkdir(login, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(login, "auth.json"), []byte("synthetic login"), 0o600); err != nil {
					t.Fatal(err)
				}
				r.checkEnv = func(env []string) {
					if !strings.Contains(strings.Join(env, "\n")+"\n", "HOME="+owner+"\n") {
						t.Fatal("owner HOME changed")
					}
				}
			case "shared lease":
				turn.CredentialHome = owner
				r.checkEnv = func(env []string) {
					joined := strings.Join(env, "\n") + "\n"
					if !strings.Contains(joined, "HOME="+owner+"\n") || !strings.Contains(joined, "CODEX_HOME="+owner+"\n") {
						t.Fatal("lease credential home changed")
					}
				}
			case "own key":
				turn.ProviderAPIKey = "synthetic-key"
				r.checkEnv = func(env []string) {
					joined := strings.Join(env, "\n") + "\n"
					if !strings.Contains(joined, "CODEX_API_KEY=synthetic-key\n") || !strings.Contains(joined, "CODEX_HOME="+filepath.Join(home, ".codex")+"\n") {
						t.Fatal("API key routing changed")
					}
				}
			}
			if _, err := codexcli.New(cfg).Run(t.Context(), turn, nil); err != nil || !r.used {
				t.Fatalf("default route did not dispatch fixture: %v", err)
			}
			if _, err := os.Lstat(filepath.Dir(filepath.Dir(r.path))); !os.IsNotExist(err) {
				t.Fatal("catalog payload survived completion")
			}
		})
	}
}

func TestDefaultCatalogLeavesUnrelatedModelsAndTurnKindsUnchanged(t *testing.T) {
	t.Parallel()
	for _, turn := range []ports.Turn{
		{Mode: ports.TurnStart, Model: models.TestSol, Tools: "product-read-v1"},
		{Mode: ports.TurnStart, Model: models.TestLuna, Tools: "none"},
		{Mode: ports.TurnResume, Model: models.TestLuna, Tools: "none", NativeHandle: "existing"},
	} {
		r := &defaultCatalogRunner{t: t}
		turn.Home, turn.Workdir, turn.UserPrompt = t.TempDir(), t.TempDir(), "original question"
		if _, err := codexcli.New(codexcli.Config{Runner: r}).Run(t.Context(), turn, nil); err != nil || !r.used {
			t.Fatal("unrelated turn changed")
		}
	}
}

func TestExplicitCatalogWinsOverDefaultAndNeverFallsBack(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"valid", "malformed", "missing model"} {
		valid := kind == "valid"
		source := filepath.Join(t.TempDir(), "master.json")
		data := strings.ReplaceAll(batchCatalog, `"slug":"luna"`, `"slug":"`+models.TestLuna+`"`)
		switch kind {
		case "malformed":
			data = "{"
		case "missing model":
			data = batchCatalog
		}
		if err := os.WriteFile(source, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		r := &defaultCatalogRunner{t: t, want: []byte(data)}
		home := t.TempDir()
		_, err := codexcli.New(codexcli.Config{Runner: r, ModelCatalogFile: source}).Run(t.Context(), ports.Turn{Mode: ports.TurnStart, Tools: "product-read-v1", Model: models.TestLuna, Home: home, Workdir: t.TempDir(), UserPrompt: "original question"}, nil)
		if valid != r.used || (!valid && !errors.Is(err, ports.ErrNotStarted)) || (valid && err != nil) {
			t.Fatal("explicit priority or refusal differs")
		}
		entries, err := os.ReadDir(home)
		if err != nil || len(entries) != 0 {
			t.Fatal("explicit turn left payload")
		}
	}
}

func TestDefaultCatalogCleansResolveRefusalAndCancellation(t *testing.T) {
	t.Parallel()
	for _, resolve := range []bool{true, false} {
		r := &defaultCatalogRunner{t: t, want: fullDefaultCatalog(t), resolve: resolve, fail: !resolve}
		home := t.TempDir()
		_, err := codexcli.New(codexcli.Config{Runner: r}).Run(t.Context(), ports.Turn{Mode: ports.TurnStart, Tools: "product-read-v1", Model: models.TestLuna, Home: home, Workdir: t.TempDir(), UserPrompt: "original question"}, nil)
		if err == nil || (resolve && r.used) || (!resolve && !r.used) {
			t.Fatal("refusal lifecycle differs")
		}
		entries, readErr := os.ReadDir(home)
		if readErr != nil || len(entries) != 0 {
			t.Fatal("refused default turn left catalog")
		}
	}
}

func (*catalogRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r *catalogRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.t.Helper()
	r.used = true
	for _, arg := range p.Argv {
		if value, ok := strings.CutPrefix(arg, "model_catalog_json="); ok {
			var err error
			r.path, err = strconv.Unquote(value)
			if err != nil {
				r.t.Fatal(err)
			}
		}
		if strings.Contains(arg, "unchanged public metadata") {
			r.t.Fatal("catalog bytes leaked to argv")
		}
	}
	if r.configured != (r.path != "") {
		r.t.Fatal("catalog override configuration differs")
	}
	if r.configured {
		data, err := os.ReadFile(r.path)
		if err != nil || string(data) != batchCatalog {
			r.t.Fatal("catalog copy differs")
		}
		private := filepath.Dir(filepath.Dir(r.path))
		if !strings.Contains(strings.Join(p.Argv, " "), strconv.Quote(private)+`="deny"`) {
			r.t.Fatal("batch catalog private parent absent from product tool denial")
		}
	}
	if string(p.Stdin) != "original question" {
		r.t.Fatal("catalog changed user stdin")
	}
	if r.fail {
		return nil, context.Canceled
	}
	return []byte("{\"type\":\"thread.started\",\"thread_id\":\"t\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}"), nil
}

func TestCatalogOptInDispatchDenialAndCleanup(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			home := t.TempDir()
			source := ""
			if configured {
				source = filepath.Join(t.TempDir(), "master.json")
				if err := os.WriteFile(source, []byte(batchCatalog), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := &catalogRunner{t: t, configured: configured, fail: fail}
			turn := ports.Turn{Mode: ports.TurnStart, Home: home, Workdir: t.TempDir(), Model: "luna", Tools: "product-read-v1", UserPrompt: "original question"}
			_, err := codexcli.New(codexcli.Config{Runner: r, ModelCatalogFile: source}).Run(t.Context(), turn, nil)
			if fail != (err != nil) || !r.used {
				t.Fatalf("failure=%v err=%v used=%v", fail, err, r.used)
			}
			entries, err := os.ReadDir(home)
			if err != nil || len(entries) != 0 {
				t.Fatal("catalog attempt home retained")
			}
		}
	}
}

func TestCatalogMissingModelRefusesBeforeDispatch(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "master.json")
	if err := os.WriteFile(source, []byte(batchCatalog), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"", "absent"} {
		r := &catalogRunner{t: t}
		home := t.TempDir()
		_, err := codexcli.New(codexcli.Config{Runner: r, ModelCatalogFile: source}).Run(t.Context(), ports.Turn{Home: home, Model: model}, nil)
		if !errors.Is(err, ports.ErrNotStarted) || r.used {
			t.Fatal("fallback dispatched")
		}
		entries, err := os.ReadDir(home)
		if err != nil || len(entries) != 0 {
			t.Fatal("refused attempt retained")
		}
	}
}
