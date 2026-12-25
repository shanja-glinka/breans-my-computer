package worksession_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

const sessionCatalog = `{"models":[{"slug":"luna","display_name":"Luna","supported_reasoning_levels":[],"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":0,"support_verbosity":false,"truncation_policy":{"mode":"bytes","limit":10000},"experimental_supported_tools":[],"use_responses_lite":false}]}`

type catalogRestartRuntime struct {
	ports.WorkSessionRuntime
	key    string
	starts int
	stops  int
}

func (r *catalogRestartRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	if r.key == "" {
		return nil, nil
	}
	return []orch.LiveWorkSession{{Key: r.key, Alive: true}}, nil
}

func (r *catalogRestartRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	r.starts++
	r.key = s.Key
	return nil
}

func (r *catalogRestartRuntime) Stop(_ context.Context, key string) error {
	if key != r.key {
		return ports.ErrWorkSessionMissing
	}
	r.stops++
	r.key = ""
	return nil
}

type catalogRestartLink struct{ ports.TerminalLink }

func TestCatalogStopAfterWorkerRestartWithOptInUnset(t *testing.T) {
	for _, tc := range []struct {
		name        string
		keepSibling bool
		parentLink  string
		leafLink    bool
		configured  bool
	}{
		{name: "empty parent removed"},
		{name: "nonempty parent preserved", keepSibling: true},
		{name: "absolute parent symlink unset", parentLink: "absolute"},
		{name: "absolute parent symlink configured", parentLink: "absolute", configured: true},
		{name: "relative parent symlink unset", parentLink: "relative"},
		{name: "relative parent symlink configured", parentLink: "relative", configured: true},
		{name: "leaf symlink unset", leafLink: true},
		{name: "leaf symlink configured", leafLink: true, configured: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := realLauncher(t)
			l.CodexModelCatalogFile = filepath.Join(t.TempDir(), "master.json")
			source := l.CodexModelCatalogFile
			if err := os.WriteFile(source, []byte(sessionCatalog), 0o600); err != nil {
				t.Fatal(err)
			}
			r := &catalogRestartRuntime{}
			cfg := hostworker.WorkSessionsConfig{
				Runtime: r, Launcher: l, Link: catalogRestartLink{}, Root: t.TempDir(), OwnLogin: true,
				InputTimeout: time.Minute, QuestionGrace: time.Second,
				Principals: []ports.PrincipalInfo{{ID: "owner", AuthMode: "cli_login", Executors: []string{"codex"}}},
			}
			manager, err := hostworker.NewWorkSessions(cfg, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			handle := func(m *hostworker.WorkSessions, kind string, args any) {
				t.Helper()
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				m.Handle(t.Context(), ports.HostCommand{Kind: kind, PrincipalID: "owner", Args: raw}, func(u ports.HostCommandUpdate) {
					if u.State != ports.CommandCompleted {
						t.Fatalf("%s refused: %s", kind, u.Reason)
					}
				})
			}
			args := launchArgs("codex", "")
			args.Model = "luna"
			handle(manager, ws1.CommandStart, args)
			parent := filepath.Join(cfg.Root, "sessions", args.Key, "home", worksession.CodexCatalogDir)
			file := filepath.Join(parent, "catalog.json")
			if data, err := os.ReadFile(file); err != nil || string(data) != sessionCatalog || r.starts != 1 {
				t.Fatal("opted-in launch did not create the exact catalog")
			}
			outside := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(outside, []byte("outside must stay"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.keepSibling {
				if err := os.WriteFile(filepath.Join(parent, "unrelated"), []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.parentLink != "" || tc.leafLink {
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				link, target := file, outside
				if tc.parentLink != "" {
					if err := os.Remove(parent); err != nil {
						t.Fatal(err)
					}
					link, target = parent, filepath.Dir(outside)
					if tc.parentLink == "relative" {
						target, err = filepath.Rel(filepath.Dir(parent), target)
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.configured {
				l.CodexModelCatalogFile = ""
			}
			cfg.Launcher = l
			restarted, err := hostworker.NewWorkSessions(cfg, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			handle(restarted, ws1.CommandStop, ws1.KeyArgs{Key: args.Key})
			if _, err := os.Lstat(file); !os.IsNotExist(err) || r.stops != 1 {
				t.Fatalf("restart stop retained catalog: %v; stops=%d", err, r.stops)
			}
			if tc.keepSibling {
				if data, err := os.ReadFile(filepath.Join(parent, "unrelated")); err != nil || string(data) != "keep" {
					t.Fatal("stop removed unrelated content")
				}
			} else if _, err := os.Lstat(parent); !os.IsNotExist(err) {
				t.Fatalf("stop retained empty catalog parent or symlink: %v", err)
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != "outside must stay" {
				t.Fatal("stop escaped the session home through a symlink")
			}
			if data, err := os.ReadFile(source); err != nil || string(data) != sessionCatalog {
				t.Fatal("stop changed the operator's master catalog")
			}
		})
	}
}

func TestCatalogFreshSessionCopyAndNativeResumeInheritance(t *testing.T) {
	t.Parallel()
	l := realLauncher(t)
	l.CodexModelCatalogFile = filepath.Join(t.TempDir(), "master.json")
	if err := os.WriteFile(l.CodexModelCatalogFile, []byte(sessionCatalog), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	args := launchArgs("codex", "original task")
	args.Model = "luna"
	launch, err := l.Launch(args, "/work", home, "")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, worksession.CodexCatalogDir, "catalog.json")
	data, err := os.ReadFile(file)
	if err != nil || string(data) != sessionCatalog {
		t.Fatal("fresh catalog bytes differ")
	}
	joined := strings.Join(launch.Argv, " ")
	if !strings.Contains(joined, "model_catalog_json=") || !strings.Contains(joined, "-s read-only -a on-request") || strings.Contains(joined, "default_permissions=") || string(launch.Input) != args.Task {
		t.Fatal("catalog changed main rights or task channel")
	}
	args.ResumeNativeID = "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
	l.CodexModelCatalogFile = "/absent/master.json"
	resumed, err := l.Launch(args, "/work", home, "")
	if err != nil || strings.Contains(strings.Join(resumed.Argv, " "), "model_catalog_json=") {
		t.Fatal("old native session was silently upgraded")
	}
	for _, path := range l.PrivateFiles(home) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatalf("runtime's os.Remove cleanup order fails: %v", err)
		}
	}
	if _, err := os.Lstat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Fatal("private catalog parent retained")
	}
}

func TestCatalogSessionRefusalPreservesExistingPromptAndRemovesOwnCopy(t *testing.T) {
	t.Parallel()
	l := realLauncher(t)
	l.CodexModelCatalogFile = filepath.Join(t.TempDir(), "master.json")
	if err := os.WriteFile(l.CodexModelCatalogFile, []byte(sessionCatalog), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	prompt := filepath.Join(home, worksession.CodexPromptFile)
	if err := os.WriteFile(prompt, []byte("active prior prompt"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := launchArgs("codex", "original task")
	args.Model = "luna"
	if _, err := l.Launch(args, "/work", home, ""); err == nil {
		t.Fatal("existing prompt overwritten")
	}
	if data, err := os.ReadFile(prompt); err != nil || string(data) != "active prior prompt" {
		t.Fatal("refusal removed preexisting prompt")
	}
	if _, err := os.Lstat(filepath.Join(home, worksession.CodexCatalogDir)); !os.IsNotExist(err) {
		t.Fatal("refusal retained owned catalog directory")
	}
}
