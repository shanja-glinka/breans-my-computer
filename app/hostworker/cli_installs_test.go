package hostworker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

type phaseLog struct {
	mu   sync.Mutex
	list []string
}

func (p *phaseLog) add(executor string, phase InstallPhase) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = append(p.list, executor+":"+map[InstallPhase]string{InstallRunning: "running", InstallFailedPhase: "failed", InstallInstalled: "installed"}[phase])
}

func (p *phaseLog) get() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.list...)
}

func quickBackoff(int) time.Duration { return time.Millisecond }

func TestProviderIssuesReportTheInstallOverTheProbe(t *testing.T) {
	issues := NewProviderIssues()
	issues.record("codex", clisupport.IssueCLIMissing)
	issues.InstallStarted("codex")
	got := issues.list()
	if len(got) != 1 || got[0] != (clisupport.ProviderIssue{Executor: "codex", Reason: clisupport.IssueInstalling}) {
		t.Fatalf("installing over a missing CLI: %+v", got)
	}
	issues.InstallProgress("codex", 34)
	issues.InstallProgress("codex", 0)
	issues.InstallProgress("codex", 100)
	issues.InstallProgress("claude", 50)
	if got := issues.list(); len(got) != 1 || got[0].Progress != 34 {
		t.Fatalf("progress: %+v", got)
	}
	issues.record("codex", clisupport.IssueProbeFailed)
	if got := issues.list(); got[0].Reason != clisupport.IssueInstalling {
		t.Fatalf("a probe during the install must not replace it: %+v", got)
	}
	issues.InstallFailed("codex", clisupport.CauseOther)
	if got := issues.list(); got[0] != (clisupport.ProviderIssue{Executor: "codex", Reason: clisupport.IssueInstallFailed, Failure: clisupport.CauseOther}) {
		t.Fatalf("failed: %+v", got)
	}
	issues.InstallProgress("codex", 60)
	if got := issues.list(); got[0].Progress != 0 {
		t.Fatalf("a failed install has no progress: %+v", got)
	}
	issues.InstallDone("codex")
	if got := issues.list(); len(got) != 0 {
		t.Fatalf("done leaves no reason: %+v", got)
	}
}

func TestCLIInstallsStartOnlyAfterTheWorkerIsReady(t *testing.T) {
	issues := NewProviderIssues()
	ready := make(chan struct{})
	started := make(chan struct{})
	installs := CLIInstalls{
		Jobs:   []CLIInstall{{Executor: "codex", Run: func(context.Context, func(int)) error { close(started); return nil }}},
		Issues: issues, Ready: ready, Reannounce: func(context.Context) error { return nil }, Backoff: quickBackoff,
	}
	installs.Begin()
	if got := issues.list(); len(got) != 1 || got[0].Reason != clisupport.IssueInstalling {
		t.Fatalf("the first report already says installing: %+v", got)
	}
	ctx := t.Context()
	done := make(chan struct{})
	go func() { installs.Run(ctx); close(done) }()
	select {
	case <-started:
		t.Fatal("the install started before the program registered")
	case <-time.After(50 * time.Millisecond):
	}
	close(ready)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the install did not start once the worker was ready")
	}
	<-done
}

func TestCLIInstallsAnnounceAfterTheCopyIsThere(t *testing.T) {
	issues := NewProviderIssues()
	ready := make(chan struct{})
	close(ready)
	phases := &phaseLog{}
	var seenInRun []clisupport.ProviderIssue
	var announcedWith []clisupport.ProviderIssue
	installs := CLIInstalls{
		Jobs: []CLIInstall{{Executor: "codex", Run: func(_ context.Context, progress func(int)) error {
			progress(34)
			seenInRun = issues.list()
			return nil
		}}},
		Issues: issues, Ready: ready, Backoff: quickBackoff, Update: phases.add,
		Reannounce: func(context.Context) error { announcedWith = issues.list(); return nil },
	}
	installs.Begin()
	installs.Run(context.Background())
	if len(seenInRun) != 1 || seenInRun[0] != (clisupport.ProviderIssue{Executor: "codex", Reason: clisupport.IssueInstalling, Progress: 34}) {
		t.Fatalf("while installing: %+v", seenInRun)
	}
	if len(announcedWith) != 0 {
		t.Fatalf("the re-announcement must see the install ended: %+v", announcedWith)
	}
	if got := phases.get(); len(got) != 3 || got[0] != "codex:running" || got[1] != "codex:running" || got[2] != "codex:installed" {
		t.Fatalf("phases: %v", got)
	}
}

func TestCLIInstallsReportFailureAndTryAgain(t *testing.T) {
	issues := NewProviderIssues()
	ready := make(chan struct{})
	close(ready)
	phases := &phaseLog{}
	attempts, announced := 0, 0
	var afterFirst []clisupport.ProviderIssue
	installs := CLIInstalls{
		Jobs: []CLIInstall{{Executor: "codex", Run: func(context.Context, func(int)) error {
			attempts++
			if attempts == 1 {
				return errors.New("registry unreachable")
			}
			return nil
		}}},
		Issues: issues, Ready: ready, Backoff: func(int) time.Duration { return 20 * time.Millisecond }, Update: phases.add,
		Reannounce: func(context.Context) error { announced++; return nil },
	}
	installs.Begin()
	done := make(chan struct{})
	go func() { installs.Run(context.Background()); close(done) }()
	deadline := time.After(5 * time.Second)
	for len(afterFirst) == 0 {
		if got := issues.list(); len(got) == 1 && got[0].Reason == clisupport.IssueInstallFailed {
			afterFirst = got
		}
		select {
		case <-deadline:
			t.Fatal("the failure was never reported")
		case <-time.After(time.Millisecond):
		}
	}
	<-done
	if attempts != 2 || announced != 1 {
		t.Fatalf("attempts=%d announced=%d", attempts, announced)
	}
	if got := issues.list(); len(got) != 0 {
		t.Fatalf("after the retry: %+v", got)
	}
	if got := phases.get(); got[len(got)-1] != "codex:installed" {
		t.Fatalf("phases: %v", got)
	}
}

func TestCLIInstallsRetryAFailedAnnouncement(t *testing.T) {
	issues := NewProviderIssues()
	ready := make(chan struct{})
	close(ready)
	calls := 0
	runs := 0
	installs := CLIInstalls{
		Jobs:   []CLIInstall{{Executor: "claude", Run: func(context.Context, func(int)) error { runs++; return nil }}},
		Issues: issues, Ready: ready, Backoff: quickBackoff,
		Reannounce: func(context.Context) error {
			calls++
			if calls == 1 {
				return errors.New("orchestrator unreachable")
			}
			return nil
		},
	}
	installs.Begin()
	installs.Run(context.Background())
	if calls != 2 || runs != 1 {
		t.Fatalf("announce calls=%d runs=%d: the install is not repeated, the announcement is", calls, runs)
	}
}

func TestCLIInstallsStopWithTheContext(t *testing.T) {
	issues := NewProviderIssues()
	ready := make(chan struct{})
	close(ready)
	ctx, cancel := context.WithCancel(context.Background())
	installs := CLIInstalls{
		Jobs: []CLIInstall{{Executor: "codex", Run: func(ctx context.Context, _ func(int)) error {
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}}},
		Issues: issues, Ready: ready, Backoff: quickBackoff, Reannounce: func(context.Context) error { t.Fatal("announced after a stop"); return nil },
	}
	installs.Run(ctx)
}
