package hostworker

import (
	"context"
	"log/slog"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"
)

type readySearchGuard struct{}

func (readySearchGuard) NativeProductToolsReady(context.Context) error { return nil }

type helperProductTools struct{}

func (helperProductTools) Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.ToolSession, error) {
	return plainSession{}, nil
}

func TestRolelessHelperSearchRequiresFrozenPermissionAndLocalGuard(t *testing.T) {
	for _, tt := range []struct {
		name           string
		allowSearch    bool
		fallbackSearch bool
		guard          ports.NativeToolGuard
	}{
		{name: "allowed", allowSearch: true, guard: readySearchGuard{}},
		{name: "catalog without search", guard: readySearchGuard{}},
		{name: "fallback permission cannot override the helper profile", fallbackSearch: true, guard: readySearchGuard{}},
		{name: "local guard unavailable", allowSearch: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := personalRoleEnvelope()
			env.Payload.PersonalRole = nil
			env.Payload.LoopParent = &orchv1.LoopParent{
				TaskID: "parent", ActionKey: "thread:turn:call", CallID: "call", AllowWebSearch: tt.allowSearch,
			}
			env.Payload.AllowWebSearch = tt.fallbackSearch
			env.Executor, env.Tools = clisupport.Claude, producttools.Catalog
			w := New(&replayLink{}, Config{
				Journal: &replayJournal{}, NativeTools: true, NativeToolGuard: tt.guard, ToolServers: helperProductTools{},
			}, slog.New(slog.DiscardHandler))
			called := false
			exec := captureReviewTurn{run: func(ctx context.Context, turn ports.Turn) {
				called = true
				wantSearch := tt.allowSearch && tt.guard != nil
				if turn.NativeTools || turn.Tools != producttools.Catalog || clipolicy.WebSearchAllowed(ctx) != wantSearch {
					t.Fatalf("helper NativeTools = %t, catalog = %q, WebSearch = %t, want WebSearch %t",
						turn.NativeTools, turn.Tools, clipolicy.WebSearchAllowed(ctx), wantSearch)
				}
			}}
			w.execute(t.Context(), &attempt{w: w, env: env}, exec, ports.Turn{Workdir: t.TempDir()}, contextstate.Continuation{})
			if !called {
				t.Fatal("helper did not reach the CLI")
			}
		})
	}
}

func TestOrdinaryClaudeChatKeepsProductReadWebSearchWithoutNativeGuard(t *testing.T) {
	env := personalRoleEnvelope()
	env.Payload.PersonalRole = nil
	env.Executor, env.Tools = clisupport.Claude, producttools.Catalog
	w := New(&replayLink{}, Config{Journal: &replayJournal{}, ToolServers: helperProductTools{}}, slog.New(slog.DiscardHandler))
	called := false
	exec := captureReviewTurn{run: func(ctx context.Context, turn ports.Turn) {
		called = true
		if turn.NativeTools || turn.Tools != producttools.Catalog || !clipolicy.WebSearchAllowed(ctx) {
			t.Fatalf("Chat NativeTools = %t, catalog = %q, WebSearch = %t", turn.NativeTools, turn.Tools, clipolicy.WebSearchAllowed(ctx))
		}
	}}
	w.execute(t.Context(), &attempt{w: w, env: env}, exec, ports.Turn{Workdir: t.TempDir()}, contextstate.Continuation{})
	if !called {
		t.Fatal("Chat did not reach the CLI")
	}
}

func TestClaudeProductReadFallbackToolsRespectFrozenProfile(t *testing.T) {
	for _, tt := range []struct {
		name        string
		roleScope   string
		observeOnly bool
		allowSearch bool
		guard       ports.NativeToolGuard
		wantNative  bool
		wantSearch  bool
	}{
		{name: "reaction fallback with observe-only grant and ready guard", roleScope: orchv1.CommandScopeObserveOnly, guard: readySearchGuard{}},
		{name: "reaction fallback with observe-only grant and no guard", roleScope: orchv1.CommandScopeObserveOnly},
		{name: "roleless reaction fallback with ready guard", observeOnly: true, guard: readySearchGuard{}},
		{name: "roleless reaction fallback with no guard", observeOnly: true},
		{name: "protected Chat fallback with ready guard", roleScope: orchv1.CommandScopeProtected, guard: readySearchGuard{}},
		{name: "protected Chat fallback with no guard", roleScope: orchv1.CommandScopeProtected},
		{name: "permitted roleless fallback with ready guard", observeOnly: true, allowSearch: true, guard: readySearchGuard{}, wantSearch: true},
		{name: "permitted roleless fallback with no guard", observeOnly: true, allowSearch: true},
		{name: "permitted protected fallback with ready guard", roleScope: orchv1.CommandScopeProtected, allowSearch: true, guard: readySearchGuard{}, wantSearch: true},
		{name: "permitted protected fallback with no guard", roleScope: orchv1.CommandScopeProtected, allowSearch: true},
		{name: "permitted observe-only fallback with ready guard", roleScope: orchv1.CommandScopeObserveOnly, allowSearch: true, guard: readySearchGuard{}, wantSearch: true},
		{name: "ordinary Chat with ready guard", guard: readySearchGuard{}, wantNative: true, wantSearch: true},
		{name: "ordinary Chat with no guard", wantSearch: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := personalRoleEnvelope()
			if tt.roleScope == "" {
				env.Payload.PersonalRole = nil
			} else {
				env.Payload.PersonalRole.CommandScope = tt.roleScope
				tool := &env.Payload.PersonalRole.Tools[0]
				tool.Command, tool.Arguments = "agent-desktop list-windows", nil
			}
			env.Payload.ObserveOnly = tt.observeOnly
			env.Payload.AllowWebSearch = tt.allowSearch
			env.Executor, env.Tools = clisupport.Claude, producttools.Catalog
			link := &personalRoleHostLinkStub{HostLink: &replayLink{}, personalRoleLinkStub: &personalRoleLinkStub{allowed: true}}
			w := New(link, Config{
				Journal: &replayJournal{}, NativeTools: true, NativeToolGuard: tt.guard, ToolServers: helperProductTools{},
				PersonalRoleRunner: &personalRoleRunnerStub{}, PersonalRoleTools: &capturedRoleTools{},
			}, slog.New(slog.DiscardHandler))
			called := false
			exec := captureReviewTurn{run: func(ctx context.Context, turn ports.Turn) {
				called = true
				if turn.NativeTools != tt.wantNative || turn.Tools != producttools.Catalog || clipolicy.WebSearchAllowed(ctx) != tt.wantSearch {
					t.Fatalf("Chat catalog = %q, NativeTools = %t, WebSearch = %t, want native %t and search %t",
						turn.Tools, turn.NativeTools, clipolicy.WebSearchAllowed(ctx), tt.wantNative, tt.wantSearch)
				}
			}}
			w.execute(t.Context(), &attempt{w: w, env: env}, exec, ports.Turn{Workdir: t.TempDir()}, contextstate.Continuation{})
			if !called {
				t.Fatal("Chat did not reach the CLI")
			}
		})
	}
}
