package hostworker

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// ProviderIssues keeps why the last probe left each executor out of the announcement (IMPL-077 G11, D-165 item 2): the host
// says it with the update status of its program instead of dropping the executor silently, so the owner sees «CLI not found»
// or «version outside the registry» rather than a request to sign in. It holds only words of the closed list.
type ProviderIssues struct {
	mu     sync.Mutex
	issues map[string]string
	// checks re-read the sign-in of each executor between registrations (review r1-computer F08), at most once per
	// loginRecheck; last is when they ran.
	checks map[string]ports.LoginChecker
	now    func() time.Time
	last   time.Time
	// installs are the executors whose checked CLI copy is being installed in the background, or failed to install (D-173 item 7);
	// they take precedence over what the probe recorded, because the probe of a copy that is not there yet only says it is missing.
	installs map[string]installState
	// own tells the version of the owner's own CLI that runs the turns of an executor while its checked copy is not installed
	// (D-181); nil or "" mean none.
	own func(executor string) string
}

// installState is where the background install of one CLI copy stands.
type installState struct {
	failed   bool
	progress int
	// cause is why the last install failed, a word of clisupport.Cause…; empty while it runs.
	cause string
}

// loginRecheck is how often the sign-in is read again between registrations: a sign-in or sign-out made in the terminal
// shows within it, without a restart.
const loginRecheck = 30 * time.Second

// WithLoginChecks sets the executors whose sign-in is read again on the status reports, and the clock; nil now uses
// time.Now.
func (p *ProviderIssues) WithLoginChecks(checks map[string]ports.LoginChecker, now func() time.Time) *ProviderIssues {
	if now == nil {
		now = time.Now
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks, p.now = checks, now
	return p
}

// WithOwnCLI sets the reader of the owner's own CLI version that stands in for a checked copy not installed yet (D-181); the
// reports name it with the install state of the executor.
func (p *ProviderIssues) WithOwnCLI(own func(executor string) string) *ProviderIssues {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.own = own
	return p
}

// refreshLogins reads the sign-in again when loginRecheck has passed. Only a sign-in reason is replaced: an executor left
// out for its CLI or version keeps that reason until the next probe.
func (p *ProviderIssues) refreshLogins() {
	p.mu.Lock()
	if len(p.checks) == 0 || p.now().Sub(p.last) < loginRecheck {
		p.mu.Unlock()
		return
	}
	p.last = p.now()
	checks := maps.Clone(p.checks)
	p.mu.Unlock()
	for executor, check := range checks {
		reason := loginIssue(check.LoginState(context.Background()))
		p.mu.Lock()
		if current := p.issues[executor]; current == "" || current == clisupport.IssueNoLogin || current == clisupport.IssueLoginUnchecked {
			if reason == "" {
				delete(p.issues, executor)
			} else {
				p.issues[executor] = reason
			}
		}
		p.mu.Unlock()
	}
}

// NewProviderIssues returns an empty record.
func NewProviderIssues() *ProviderIssues {
	return &ProviderIssues{issues: map[string]string{}, installs: map[string]installState{}}
}

// InstallStarted marks the CLI copy of the executor as being installed, with no progress yet; it also ends a failure of an
// earlier attempt, so the owner sees the retry.
func (p *ProviderIssues) InstallStarted(executor string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.installs[executor] = installState{}
}

// InstallProgress sets the percent downloaded (1-99) of an install that is running; any other value or an executor not being
// installed is ignored.
func (p *ProviderIssues) InstallProgress(executor string, percent int) {
	if p == nil || percent < 1 || percent > 99 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := p.installs[executor]; ok && !s.failed {
		p.installs[executor] = installState{progress: percent}
	}
}

// InstallFailed marks the install of the executor as failed, for the reason of the closed list (an unknown word is clisupport.CauseOther);
// the program tries again later and says so by InstallStarted.
func (p *ProviderIssues) InstallFailed(executor, cause string) {
	if p == nil {
		return
	}
	if !clisupport.ValidCause(cause) {
		cause = clisupport.CauseOther
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.installs[executor] = installState{failed: true, cause: cause}
}

// InstallDone ends the install of the executor: the copy is there. The old reason of the probe is dropped, so the provider is
// reported as not yet announced until the next registration probes the copy.
func (p *ProviderIssues) InstallDone(executor string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.installs, executor)
	delete(p.issues, executor)
}

// record stores the reason of an executor the probe left out; an empty reason clears it (the executor is announced).
func (p *ProviderIssues) record(executor, reason string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if reason == "" {
		delete(p.issues, executor)
		return
	}
	p.issues[executor] = reason
}

// list returns the reasons in executor order.
func (p *ProviderIssues) list() []clisupport.ProviderIssue {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	reasons := maps.Clone(p.issues)
	progress := map[string]int{}
	var installing []string
	installWord := map[string]string{}
	causes := map[string]string{}
	for executor, s := range p.installs {
		installWord[executor] = clisupport.IssueInstalling
		if s.failed {
			installWord[executor] = clisupport.IssueInstallFailed
			causes[executor] = s.cause
		} else {
			progress[executor] = s.progress
		}
		installing = append(installing, executor)
	}
	own := p.own
	p.mu.Unlock()
	// Asked outside the lock: the first reading of a CLI's version runs the CLI.
	using := map[string]string{}
	if own != nil {
		for _, executor := range installing {
			using[executor] = own(executor)
		}
	}
	out := make([]clisupport.ProviderIssue, 0, len(reasons)+len(installWord))
	issueOf := map[string]clisupport.ProviderIssue{}
	for executor, reason := range reasons {
		issueOf[executor] = clisupport.ProviderIssue{Executor: executor, Reason: reason}
	}
	for executor, word := range installWord {
		issue := issueOf[executor]
		issue.Executor, issue.Progress, issue.Using, issue.Failure = executor, progress[executor], using[executor], causes[executor]
		if issue.Reason == clisupport.IssueNoLogin || issue.Reason == clisupport.IssueLoginUnchecked {
			// A sign-in the CLI lacks is not hidden by the install: the two are told apart (D-181).
			issue.Install = word
		} else {
			issue.Reason = word
		}
		issueOf[executor] = issue
	}
	for _, issue := range issueOf {
		out = append(out, issue)
	}
	slices.SortFunc(out, func(a, b clisupport.ProviderIssue) int { return strings.Compare(a.Executor, b.Executor) })
	if !clisupport.ValidIssues(out) {
		return nil
	}
	return out
}

// Program adds the reasons to every update status base reports; a base that reports none stays none, since a report
// without a state is not accepted.
func (p *ProviderIssues) Program(base func() *ports.ProgramStatus) func() *ports.ProgramStatus {
	if base == nil || p == nil {
		return base
	}
	return func() *ports.ProgramStatus {
		status := base()
		if status == nil {
			return nil
		}
		p.refreshLogins()
		out := *status
		out.Providers = p.list()
		return &out
	}
}

// probeIssue names why a probe left an executor out: a missing binary, a version outside the registry, or a CLI that did
// not answer its version probe.
func probeIssue(err error, caps ports.Capabilities) string {
	switch {
	case err != nil && (errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)):
		return clisupport.IssueCLIMissing
	case err != nil:
		return clisupport.IssueProbeFailed
	case caps.Blocked != "" && strings.Contains(caps.Blocked, "isolation"):
		// Not a version matter: the shell tool needs isolation the host lacks. Only a shared host meets it, and it has no
		// owner to tell.
		return clisupport.IssueProbeFailed
	case caps.Blocked != "":
		return clisupport.IssueVersionUnsupported
	}
	// The executor is still announced whatever its sign-in (a wrong «no sign-in» must not take a working provider away);
	// the reason tells the owner why its turns would fail, or that the sign-in was not checked.
	return loginIssue(caps.Login)
}

// loginIssue names the reason of a sign-in state; a present one, and a platform host's empty one, have none.
func loginIssue(state string) string {
	switch state {
	case ports.LoginMissing:
		return clisupport.IssueNoLogin
	case ports.LoginUnchecked:
		return clisupport.IssueLoginUnchecked
	}
	return ""
}
