package hostworker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestProbeIssueNamesTheReason(t *testing.T) {
	missing := &exec.Error{Name: "claude", Err: exec.ErrNotFound}
	cases := []struct {
		err  error
		caps ports.Capabilities
		want string
	}{
		{missing, ports.Capabilities{}, clisupport.IssueCLIMissing},
		{fmt.Errorf("claude --version: %w", errors.New("exit 1")), ports.Capabilities{}, clisupport.IssueProbeFailed},
		{nil, ports.Capabilities{Blocked: "обновите claude до ≥ 2.1.325 (установлена 2.0.1)"}, clisupport.IssueVersionUnsupported},
		{nil, ports.Capabilities{Blocked: "shell tool without process isolation"}, clisupport.IssueProbeFailed},
		{nil, ports.Capabilities{Login: ports.LoginMissing}, clisupport.IssueNoLogin},
		{nil, ports.Capabilities{Login: ports.LoginUnchecked}, clisupport.IssueLoginUnchecked},
		{nil, ports.Capabilities{Login: ports.LoginPresent}, ""},
		{nil, ports.Capabilities{}, ""},
	}
	for _, c := range cases {
		if got := probeIssue(c.err, c.caps); got != c.want {
			t.Fatalf("probeIssue(%v, %q) = %q, want %q", c.err, c.caps.Blocked, got, c.want)
		}
	}
}

func TestProviderIssuesGoWithEveryProgramReport(t *testing.T) {
	issues := NewProviderIssues()
	if issues.Program(nil) != nil {
		t.Fatal("a host without a program reports no status")
	}
	base := func() *ports.ProgramStatus { return &ports.ProgramStatus{State: "current", Since: time.Unix(1, 0)} }
	program := issues.Program(base)
	issues.record("codex", clisupport.IssueCLIMissing)
	issues.record("claude", clisupport.IssueVersionUnsupported)
	got := program()
	if len(got.Providers) != 2 || got.Providers[0] != (clisupport.ProviderIssue{Executor: "claude", Reason: clisupport.IssueVersionUnsupported}) || got.Providers[1].Executor != "codex" {
		t.Fatalf("providers = %+v", got.Providers)
	}
	issues.record("claude", "")
	if got := program(); len(got.Providers) != 1 || got.Providers[0].Executor != "codex" {
		t.Fatalf("a probe that announces the executor clears its reason: %+v", got.Providers)
	}
	var none *ProviderIssues
	none.record("codex", clisupport.IssueCLIMissing)
	if none.list() != nil {
		t.Fatal("a nil record holds nothing")
	}
}

type fixedLogin struct{ state *string }

func (f fixedLogin) LoginState(context.Context) string { return *f.state }

// TestSignInIsReadAgainBetweenRegistrations: a sign-in made in the terminal shows on a later status report without a new
// probe, at most once per loginRecheck; a reason of the CLI itself is never replaced (review r1-computer F08).
func TestSignInIsReadAgainBetweenRegistrations(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	codex, claude := ports.LoginMissing, ports.LoginMissing
	issues := NewProviderIssues().WithLoginChecks(map[string]ports.LoginChecker{"codex": fixedLogin{&codex}, "claude": fixedLogin{&claude}}, func() time.Time { return now })
	issues.record("claude", clisupport.IssueCLIMissing)
	program := issues.Program(func() *ports.ProgramStatus { return &ports.ProgramStatus{State: "current", Since: now} })
	if got := program().Providers; len(got) != 2 || got[0].Reason != clisupport.IssueCLIMissing || got[1].Reason != clisupport.IssueNoLogin {
		t.Fatalf("first report: %+v", got)
	}
	codex = ports.LoginPresent
	if got := program().Providers; len(got) != 2 {
		t.Fatalf("read again before loginRecheck: %+v", got)
	}
	now = now.Add(loginRecheck)
	if got := program().Providers; len(got) != 1 || got[0].Executor != "claude" || got[0].Reason != clisupport.IssueCLIMissing {
		t.Fatalf("after the sign-in: %+v", got)
	}
	codex = ports.LoginUnchecked
	now = now.Add(loginRecheck)
	if got := program().Providers; len(got) != 2 || got[1].Reason != clisupport.IssueLoginUnchecked {
		t.Fatalf("unchecked: %+v", got)
	}
}

// D-181 review: a CLI that has no sign-in is not made ready by the install of the own copy behind it, and a failed install tells its
// cause beside the owner's CLI.
func TestInstallStateAndSignInAreReportedApart(t *testing.T) {
	p := NewProviderIssues().WithOwnCLI(func(executor string) string {
		if executor == clisupport.Claude {
			return clisupport.ClaudeFrom
		}
		return ""
	})
	p.record(clisupport.Claude, clisupport.IssueNoLogin)
	p.InstallStarted(clisupport.Claude)
	got := p.list()
	if len(got) != 1 || got[0].Reason != clisupport.IssueNoLogin || got[0].Install != clisupport.IssueInstalling || got[0].Using != clisupport.ClaudeFrom {
		t.Fatalf("the install hid the sign-in: %+v", got)
	}
	p.InstallFailed(clisupport.Claude, clisupport.CauseStall)
	got = p.list()
	if len(got) != 1 || got[0].Reason != clisupport.IssueNoLogin || got[0].Install != clisupport.IssueInstallFailed || got[0].Failure != clisupport.CauseStall {
		t.Fatalf("the failed install: %+v", got)
	}
	// With no sign-in matter the install is the reason itself, as before.
	q := NewProviderIssues()
	q.InstallFailed(clisupport.Codex, "some error text")
	if got := q.list(); len(got) != 1 || got[0].Reason != clisupport.IssueInstallFailed || got[0].Install != "" || got[0].Failure != clisupport.CauseOther {
		t.Fatalf("install reason: %+v", got)
	}
}
