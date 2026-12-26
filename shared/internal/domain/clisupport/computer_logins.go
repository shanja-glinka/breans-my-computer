package clisupport

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// FactsFromWorker reads the same safe readiness facts for every consumer of the worker projection.
func FactsFromWorker(w personalv1.Worker, consented bool, now time.Time) ComputerFacts {
	f := ComputerFacts{State: w.State, HostState: w.HostState, LastSeenAt: w.LastSeenAt, Executors: w.Scope.ExecutorSet(), Consented: consented, Now: now}
	for _, a := range w.Announcements {
		if a.Executor == Claude || a.Executor == Codex || wire.APIExecutor(a.Executor) {
			f.Announced = append(f.Announced, a.Executor)
		}
	}
	if len(w.Announcements) == 0 && w.CLIVersion != "" {
		// A host before the sets announces nothing per executor: its one executor counts once it registered a version.
		f.Announced = append(f.Announced, w.Scope.Executor)
	}
	if w.Program != nil {
		f.Logins = w.Program.Logins
		for _, i := range w.Program.Providers {
			f.Issues = append(f.Issues, ProviderIssue(i))
		}
	}
	return f
}

// loginReadiness ranks the enabled sign-ins of an announced executor after consent.
func loginReadiness(logins wire.ProviderLogins, executor, issue string, now time.Time) (string, *time.Time) {
	for _, report := range logins {
		if report.Executor == executor && len(report.Items) > 0 {
			return reportedLoginReadiness(report, issue, now)
		}
	}
	switch issue {
	case IssueNoLogin, IssueLoginUnchecked:
		return issue, nil
	default:
		return ProviderReady, nil
	}
}

// LoginConfirmed reports whether a successful turn stands behind a sign-in the computer calls ready: it has worked since a verified success, or it
// completed the last turn. Without one the sign-in is only not refused yet, and nobody is told that it is ready (D-232 item 1).
func LoginConfirmed(report wire.ExecutorLogins, item wire.LoginItem) bool {
	return !item.VerifiedAt.IsZero() || item.ID != "" && item.ID == report.Current
}

func reportedLoginReadiness(report wire.ExecutorLogins, issue string, now time.Time) (string, *time.Time) {
	states := make(map[string]*time.Time)
	enabled := false
	unchecked := 0
	for _, item := range report.Items {
		if !item.Enabled {
			continue
		}
		enabled = true
		switch item.State {
		case "ready":
			if LoginConfirmed(report, item) {
				return ProviderReady, nil
			}
			unchecked++
		case "unchecked":
			unchecked++
		case "limited", "failing":
			if item.Until != nil && !item.Until.After(now) {
				unchecked++
				continue
			}
			state := ProviderLimited
			if item.State == "failing" {
				state = ProviderNotAnswering
			}
			if previous := states[state]; previous == nil || item.Until != nil && item.Until.Before(*previous) {
				states[state] = item.Until
			}
		case ProviderNeedsLogin, ProviderNeedsConfirm, ProviderNeedsBilling:
			states[item.State] = nil
		}
	}
	if !enabled {
		return ProviderDisabled, nil
	}
	if unchecked > 0 {
		if issue == IssueNoLogin && unchecked == 1 {
			return IssueNoLogin, nil
		}
		return IssueLoginUnchecked, nil
	}
	for _, state := range []string{ProviderLimited, ProviderNotAnswering, ProviderNeedsLogin, ProviderNeedsConfirm, ProviderNeedsBilling} {
		if until, ok := states[state]; ok {
			return state, until
		}
	}
	return ProviderPending, nil
}
