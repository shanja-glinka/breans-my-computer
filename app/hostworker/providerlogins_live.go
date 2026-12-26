package hostworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// LoginServerFunc builds the process spec of the live Codex app-server of a login other than the default one, and a release of what it
// prepared: the server runs the login's own private copy of its command, in a Codex home of its own (IMPL-084 D-192 §8). It is called
// once for each login and generation, when a conversation first needs the server.
type LoginServerFunc func(ctx context.Context, principal string, login providerlogins.Login) (ports.AgentServerSpec, func() error, error)

// errNoLiveLogin is the failure of a live conversation that no login of the computer can serve.
var errNoLiveLogin = errors.New("no provider login can serve the live conversation")

// errLiveLoginGone is the failure of a conversation whose login was removed, or whose generation changed.
var errLiveLoginGone = errors.New("the provider login of the live conversation is gone")

// liveRun is the login a live turn runs on: the route the registry gave, and the function that ends its count of running turns. circle
// tells a turn whose login was chosen among several, and which may go on to the next one, from a turn of an executor that always runs on
// the computer's own login.
type liveRun struct {
	route  LoginRoute
	end    func()
	circle bool
}

// WithLogins gives the live loop the provider logins of this computer (IMPL-084 D-192 §8): a new Codex conversation starts on the login the
// registry chooses, its server and its home are the login's own, and before every turn the conversation takes the first ready login in the
// owner's order, as a turn of Work does (D-192 item 13): on another login than its thread's it starts anew there, with the recap; with none, the
// input ends with the typed cause. A nil routes or server leaves the loop as it was. Call it before Start.
func (l *AssistantLoops) WithLogins(routes LoginRoutes, server LoginServerFunc) *AssistantLoops {
	if routes != nil && server != nil {
		l.logins, l.loginServer = routes, server
	}
	return l
}

// liveLogins reports whether the live loop chooses logins for executor: only Codex serves live conversations on a personal computer.
func (l *AssistantLoops) liveLogins(executor string) bool {
	return l.logins != nil && l.loginServer != nil && executorOf(executor) == loopExecutorCodex
}

// chooseLive decides the login the next input of s runs on and keeps it as the session's choice. An input steered into a running turn stays
// on the login of that turn. Before every other turn the registry chooses as for a turn of Work (D-192 item 13, IMPL-087 live r6): the first
// login in the owner's order that is ready, after the login a carried turn left when the turn goes round its circle. A conversation therefore
// leaves a login switched off, removed, signed out or limited, and comes back to a login above it in the order once that one is ready again.
// rebound is true when the thread's login is not the one chosen: the caller then opens a new thread on the chosen one, with its bootstrap (the
// recap). err is errNoLiveLogin when no login can run the turn; the caller ends the input with the typed cause.
func (l *AssistantLoops) chooseLive(s *loopSession, executor string, fresh bool) (rebound bool, err error) {
	if !l.liveLogins(executor) {
		return false, nil
	}
	now := l.cfg.Now()
	s.mu.Lock()
	id, generation, thread, running := s.st.LoginID, s.st.LoginGeneration, s.st.ThreadID, s.st.ActiveTurn != ""
	s.mu.Unlock()
	s.mu.Lock()
	leave := s.liveLeave
	s.mu.Unlock()
	current, found := l.threadLogin(id, generation)
	if !fresh && thread != "" && found && current.ID != leave && running {
		// The input joins the turn that runs: the turn's login is not changed under it.
		l.setLive(s, LoginRoute{Login: current})
		return false, nil
	}
	var route LoginRoute
	var ok bool
	switch {
	case leave != "":
		// A turn carried off a login goes on round the circle of the conversation (IMPL-087 r3 N02): after the login it left, in the owner's
		// order, never back to a login it already left, so A → B never comes back to A while C can run it.
		route, ok = l.logins.SelectAfter(loopExecutorCodex, l.logins.Circle(liveCircleJob(s.key), loopExecutorCodex), l.liveCapable, now)
	case !l.logins.Available(loopExecutorCodex, "", l.liveCapable, now) && !l.logins.AwaitsSignIn(loopExecutorCodex, l.liveCapable, now):
		// Every login waits: for its limit, a payment, a confirmation or an answer. A live turn is not started on the login whose limit ends
		// first, as Select would choose for a turn of Work that waits for it: the provider would refuse it again at once. The input ends with the
		// typed cause instead — when every login is limited, the limit with the earliest reset, which the chat shows as «limit until …» — and the
		// next input after the reset runs as usual (D-192 item 13, IMPL-087 R4-02). Nothing is chosen, so no switch is recorded. A login that
		// waits for a sign-in is tried: the person signs in again outside Breans and then repeats the message (D-232 item 2).
	default:
		route, ok = l.logins.Select(loopExecutorCodex, l.liveCapable, now)
	}
	if ok {
		s.mu.Lock()
		s.liveLeave = ""
		s.mu.Unlock()
	}
	if !ok {
		// No switched-on login can run the turn, not even after its limit: the conversation does not go on on its old login, which may be
		// switched off or signed out (IMPL-087 live r6).
		return false, errNoLiveLogin
	}
	l.setLive(s, route)
	return !fresh && thread != "" && (!found || route.Login.ID != current.ID), nil
}

// endWithoutLogin ends the input with id, which no login of the computer can run, with the typed cause of the closed circle of logins
// (D-192 item 13, IMPL-087 live r6): the person reads why and what to do in «Providers», not a silent wait. Nothing was sent, so the input ends
// undelivered, not with an unknown outcome: Orchestrator holds every later strict input of the pair behind an earlier one whose outcome is
// unknown and whose inbox receipt it never got (StrictOrderBlockingInput), and this input ends before its queued receipt is reported, so the
// next message would wait until the deadline of this one (IMPL-087 live r7). The circle of the conversation is dropped, so the next input
// starts from the owner's order again.
func (l *AssistantLoops) endWithoutLogin(s *loopSession, id string) {
	cause := closedCode(l.logins, loopExecutorCodex, l.liveCapable, l.cfg.Now())
	s.mu.Lock()
	in := s.st.Inputs[id]
	if in == nil || in.Given || loopTerminal(in.Status) {
		s.mu.Unlock()
		return
	}
	in.Status, in.Reason = loopv1.StatusUndelivered, cause
	in.Stages.DoneMS = l.sinceTaken(in)
	// The input is closed in its order: the next one reads as the next message, not as one after a gap.
	if seq := in.Args.Input.Seq; seq > s.st.LastSeq {
		s.st.LastSeq = seq
	}
	_ = l.save(s)
	s.mu.Unlock()
	l.cfg.Log.WarnContext(l.ctx, "loop input has no provider login", slog.String("session", s.key), slog.String("command", id), slog.String("cause", cause))
	l.liveEndCircle(s.key)
	s.pokeReports()
}

// threadLogin is the login the thread of a state runs on: the default login when the state names none, which is every state kept before
// the logins, and otherwise the login of that ID at that generation. found is false when there is none.
func (l *AssistantLoops) threadLogin(id string, generation int64) (providerlogins.Login, bool) {
	if id == "" {
		return l.logins.Default(loopExecutorCodex)
	}
	login, ok := l.logins.Login(id)
	return login, ok && login.Generation == generation
}

// liveCapable reports whether a login can serve a live conversation: the default login always, any other only through its own private copy
// of its command, which is a command login.
func (l *AssistantLoops) liveCapable(login providerlogins.Login) bool {
	return login.Kind == providerlogins.KindDefault || login.Kind == providerlogins.KindCommand
}

// setLive keeps route as the choice of the session and tells the report which login the live loop uses.
func (l *AssistantLoops) setLive(s *loopSession, route LoginRoute) {
	s.mu.Lock()
	s.liveChoice = &route
	s.mu.Unlock()
	l.logins.UseLive(loopExecutorCodex, route.Login.ID)
}

// liveStateLogin is the login a new thread of s is written under: nothing for the default login, so the state keeps the shape and the
// paths it had before the logins. The caller holds s.mu.
func (s *loopSession) liveStateLogin() (id string, generation int64) {
	if s.liveChoice == nil || s.liveChoice.Login.Kind == providerlogins.KindDefault {
		return "", 0
	}
	return s.liveChoice.Login.ID, s.liveChoice.Login.Generation
}

// serverLogin returns the login whose server serves s now, and whether the key and the spec of the server are the login's own: the default
// login keeps the paths it had. The session's choice serves an input; recovery reads the history of a thread through the login the state names.
func (l *AssistantLoops) serverLogin(s *loopSession, executor string, fromState bool) (login providerlogins.Login, own bool, err error) {
	if !l.liveLogins(executor) {
		return providerlogins.Login{}, false, nil
	}
	s.mu.Lock()
	choice, id, generation := s.liveChoice, s.st.LoginID, s.st.LoginGeneration
	s.mu.Unlock()
	if choice != nil && !fromState {
		return choice.Login, choice.Login.Kind != providerlogins.KindDefault, nil
	}
	login, found := l.threadLogin(id, generation)
	if !found {
		return providerlogins.Login{}, false, errLiveLoginGone
	}
	return login, login.Kind != providerlogins.KindDefault, nil
}

// serverKeyOf is the key of the live server of executor and principal on login: a login's own server is told apart by its ID and generation.
func serverKeyOf(key string, login providerlogins.Login, own bool) string {
	if !own {
		return key
	}
	return key + "\x00login\x00" + login.ID + "#" + strconv.FormatInt(login.Generation, 10)
}

// liveBegin counts the turn that just started on the login it runs on: the one the session chose, or the computer's own login for an
// executor whose conversations have no circle (Claude), so that what the provider says of that login is known to every screen and to the
// turns of Work (IMPL-129). It holds nothing: the count ends once, in [AssistantLoops.liveEnded]. The caller holds s.mu.
func (l *AssistantLoops) liveBegin(s *loopSession, executor string) {
	if l.logins == nil {
		return
	}
	run := &liveRun{circle: s.liveChoice != nil}
	if run.circle {
		run.route = *s.liveChoice
		// The trial of an unchecked login belongs to the turn from now on: its outcome releases it.
		s.liveChoice.Trial = false
	} else {
		login, ok := l.logins.Default(executorOf(executor))
		if !ok {
			return
		}
		run.route = LoginRoute{Login: login}
	}
	if s.liveTurn != nil && s.liveTurn.end != nil {
		s.liveTurn.end()
	}
	run.end = l.logins.Begin(run.route)
	s.liveTurn = run
}

// liveTaken takes the running turn's login away from s, so that its outcome is recorded and its count ends once. The caller holds s.mu.
func (s *loopSession) liveTaken() *liveRun {
	run := s.liveTurn
	s.liveTurn = nil
	return run
}

// liveEnded records the outcome of the turn that ran on run and ends its count. Every end of a live turn calls it once: a completed or
// failed turn with its typed cause, a lost turn or a lost server without one. A nil run does nothing.
func (l *AssistantLoops) liveEnded(run *liveRun, key, turn string, outcome providerlogins.Outcome) {
	if run == nil {
		return
	}
	// The outcome is recorded before the count ends, so a login that shows no running turn already shows what the turn did to it.
	l.logins.Report(run.route, "loop:"+key+":"+run.route.Login.ID+":"+turn, outcome, l.cfg.Now())
	if run.end != nil {
		run.end()
	}
}

// liveRelease gives back the trial a choice reserved when the turn it was for never started.
func (l *AssistantLoops) liveRelease(s *loopSession) {
	if l.logins == nil {
		return
	}
	s.mu.Lock()
	choice := s.liveChoice
	reserved := choice != nil && choice.Trial
	if reserved {
		choice.Trial = false
	}
	var route LoginRoute
	if reserved {
		route = *choice
	}
	s.mu.Unlock()
	if reserved {
		l.logins.Report(route, "loop:"+s.key+":pre:"+strconv.FormatUint(l.liveSeq.Add(1), 10), providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown}, l.cfg.Now())
	}
}

// liveRequeue reports whether the inputs of a live turn that failed with ev go back to the queue for the next login (IMPL-087): the server
// named a reason to leave the login (a limit, a lost sign-in, a billing refusal, a connection failure), the turn did no action — no tool call
// started (FirstActMS) and nothing reached the person (the caller checks that the turn was not visible and left no text) — each input went
// back fewer times than an executor has logins, and another login can serve the conversation now. The protected writes of thread/start,
// thread/resume, turn/start and turn/steer are transport, not actions (IMPL-087 r2): they may be in the journal, each closed with a known
// outcome Messenger acknowledged, and the next login sends them again under a fresh basis check (loops_writes.go). A write whose outcome is
// unknown or not yet acknowledged keeps the turn where it is. The login the turn left is recorded in the circle of the conversation, so the
// next input opens a new thread with the recap on the next login of the circle (IMPL-087 r3 N02). The caller holds s.mu.
func (l *AssistantLoops) liveRequeue(s *loopSession, inputs []string, ev ports.AgentEvent) bool {
	run := s.liveTurn
	now := l.cfg.Now()
	outcome := liveOutcome(ev, now)
	if l.logins == nil || run == nil || !run.circle || len(inputs) == 0 || !switchOutcome(outcome) {
		return false
	}
	if !untouched(s, inputs) {
		return false
	}
	// The refusal is recorded on its login before the circle is judged (IMPL-087 R4-02): a closed circle names the cause from the logins'
	// states, and the login that just refused the turn is still ready until its outcome is recorded — a limit on it after a limit on the login
	// before read as a mixed cause, not as the limit with its earliest reset. The record is under the attempt ID liveEnded reports, so its
	// report of the same outcome changes nothing.
	l.logins.Report(run.route, "loop:"+s.key+":"+run.route.Login.ID+":"+s.st.ActiveTurn, outcome, now)
	// The circle of the conversation holds the logins its turn already left, on disk like the circle of a work turn (IMPL-087 r3 N02).
	job := liveCircleJob(s.key)
	circle := l.logins.Circle(job, loopExecutorCodex)
	unvisited := func(login providerlogins.Login) bool {
		return l.liveCapable(login) && !slices.Contains(circle.Visited, login.ID)
	}
	if !l.logins.Available(loopExecutorCodex, run.route.Login.ID, unvisited, now) {
		// The circle is closed: the inputs end with the typed cause, the limit with its earliest reset or what the logins wait for.
		s.liveClosed = closedCode(l.logins, loopExecutorCodex, l.liveCapable, now)
		return false
	}
	// The turn is carried only when the login it leaves is recorded: a lost record could bring it back to this login.
	if !l.logins.Visit(job, loopExecutorCodex, run.route.Login.ID, providerlogins.OutcomeReason(outcome)) {
		return false
	}
	s.liveLeave = run.route.Login.ID
	return true
}

// untouched reports whether nothing the turn of inputs did can be repeated or lost: no act began and every write of it is closed. The
// caller holds the session lock.
func untouched(s *loopSession, inputs []string) bool {
	for _, id := range inputs {
		in := s.st.Inputs[id]
		if in == nil || in.unsaved || in.Stages.FirstActMS != 0 || in.LoginRetries >= providerlogins.MaxLogins || !transportClosed(in) {
			return false
		}
	}
	return true
}

// refusedCode is the typed cause of a turn the provider refused on the only login its conversation has (a live conversation of Claude has
// no circle of logins), or "" when the turn failed for another reason.
func refusedCode(ev ports.AgentEvent, now time.Time) string {
	switch outcome := liveOutcome(ev, now); outcome.Kind {
	case providerlogins.OutcomeLimited:
		return (&ports.ProviderLimitError{ResetAt: ev.LimitUntil}).Code()
	case providerlogins.OutcomeNeedsLogin, providerlogins.OutcomeNeedsBilling:
		return orch.LoginsExhaustedCode(providerlogins.OutcomeReason(outcome))
	}
	return ""
}

// liveCircleJob is the key of the circle of logins of the live conversation of a session in the registry: a live conversation is no job,
// so its key is told apart from every job ID.
func liveCircleJob(key string) string {
	return "live:" + key
}

// liveEndCircle drops the circle of the live conversation of the session with key once its turn ended without being carried on, so the
// next turn starts again from the owner's order. Nothing is written when there is none.
func (l *AssistantLoops) liveEndCircle(key string) {
	if l.logins != nil {
		l.logins.EndCircle(liveCircleJob(key), loopExecutorCodex)
	}
}

// transportClosed reports whether every protected write of in is closed: its outcome is known (written or not written) and Messenger
// acknowledged it. Only such an input can be sent again on another login. The caller holds the session lock.
func transportClosed(in *loopInput) bool {
	for _, w := range in.Writes {
		if !w.Acked || w.sending || (w.Request.Outcome != loopv1.WriteWritten && w.Request.Outcome != loopv1.WriteNotWritten) {
			return false
		}
	}
	return true
}

// liveOutcome is the outcome of a live turn that ended with ev: success when it completed, the typed cause when the server named one, and
// otherwise the unknown outcome, which changes no health.
func liveOutcome(ev ports.AgentEvent, now time.Time) providerlogins.Outcome {
	switch {
	case ev.Status == "completed":
		return providerlogins.Outcome{Kind: providerlogins.OutcomeSuccess}
	case ev.ErrorKind == ports.ErrorKindRateLimit && !ev.LimitUntil.IsZero():
		return OutcomeOf(&ports.ProviderLimitError{ResetAt: ev.LimitUntil}, now)
	case ev.ErrorKind != "":
		return OutcomeOf(&ports.ProviderFailure{Kind: ev.ErrorKind, Err: fmt.Errorf("live turn ended %s", ev.Status)}, now)
	}
	return providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown}
}
