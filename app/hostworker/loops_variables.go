package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

// VariableRegistry separates public metadata from execution-only values.
type VariableRegistry interface {
	List() ([]ws1.Variable, error)
	Resolve([]string) (map[string]string, []string, error)
}

// VariableRunner starts the isolated process and returns filtered text only.
type VariableRunner func(context.Context, []string, string, map[string]string, []string) (string, error)

// UseVariables attaches the local registry and guarded executor before Start.
func (l *AssistantLoops) UseVariables(v VariableRegistry, run VariableRunner) {
	l.variables, l.runVariable = v, run
}

// VariablesReady requires the personal device gate even for unattended work.
func (l *AssistantLoops) VariablesReady() bool {
	return l != nil && !l.cfg.System && l.variables != nil && l.runVariable != nil && l.cfg.Devices != nil
}

// VariableRoleRunner runs a checked command through the personal registry.
type VariableRoleRunner interface {
	VariablesReady() bool
	VariableRoleAccess(*orchv1.LoopParent) (bool, bool)
	RunVariableRole(context.Context, *orchv1.LoopParent, string, orchv1.PersonalRoleTool, map[string]string) ports.PersonalRoleToolResult
}

type (
	variableReadKey     struct{}
	variableApprovedKey struct{}
	variableCall        struct {
		turn   string // direct commands end with their turn; helpers have their own lifetime
		cancel context.CancelFunc
		done   chan struct{}
	}
)

// stopTurnVariable cancels a direct command as soon as its turn ends. The
// caller holds the session lock, so the runner cannot deliver a late result.
func (s *loopSession) stopTurnVariable(turn string) {
	if turn != "" && s.variableCall != nil && s.variableCall.turn == turn {
		s.variableCall.cancel()
	}
}

type variableParent struct {
	privateRead bool
	native      bool
	press       bool
	task        string
	expires     time.Time
}

const variableBlocked = "Registry commands require the owner's request, an open computer and confirmation after outside text. Do not retry another way."

const unknownBoot = "unknown"

// Neither a host restart nor an unavailable boot identifier proves shutdown.
func differentBoot(saved, current string) bool {
	return saved != "" && saved != unknownBoot && current != "" && current != unknownBoot && saved != current
}

// variableFailedNote carries the reason on to the person, who sees only the words of the agent.
const variableFailedNote = "\n\nTell the owner this reason in their language and what they can do. Never call it a failure without a reason."

func (l *AssistantLoops) variableAccess(s *loopSession) bool {
	return !l.variableUntil(s).IsZero()
}

func (l *AssistantLoops) variableUntil(s *loopSession) time.Time {
	if !l.VariablesReady() || s.handsStopping || s.st.HandsStop != "" || s.st.RecoveredLive {
		return time.Time{}
	}
	return l.cfg.Devices.AccessUntil(s.st.ConversationID)
}

// variableInput checks the provenance of the live turn while the session is locked.
func (l *AssistantLoops) variableInput(s *loopSession, req loopv1.ActRequest, run bool) *loopv1.Input {
	st := &s.st
	turn := st.ActiveTurn
	first := st.Inputs[firstOf(req.CommandIDs)]
	if first == nil || !l.VariablesReady() || run && !l.variableAccess(s) || turn == "" || s.interrupting == turn || s.refusedTurn == turn || s.handsEnding == turn ||
		!strings.HasPrefix(req.ActionKey, loopv1.ActionKey(st.ThreadID, turn, "")) || !slices.Equal(req.CommandIDs, s.took(st.TurnInputs)) || req.ConversationID != st.ConversationID {
		return nil
	}
	m := first.Args.Manifest
	if run && (!m.Hands || !st.Hands) || !loopv1.ComputerToolProfile(m.ToolProfile) || !slices.ContainsFunc(m.Tools, func(t loopv1.ManifestTool) bool { return t.Name == loopv1.ToolVariables }) {
		return nil
	}
	for _, id := range req.CommandIDs {
		in := st.Inputs[id]
		if in == nil || in.Args.Input.TelegramScope != "" || in.Args.Input.HandsOff != "" {
			return nil
		}
	}
	input := &first.Args.Input
	switch input.Kind {
	case loopv1.KindMessage, loopv1.KindAssignment, loopv1.KindCommission, loopv1.KindChoice:
		return input
	}
	return nil
}

func cleanVariableTurn(s *loopSession, req loopv1.ActRequest) bool {
	return req.ReadForeign != nil && !*req.ReadForeign && req.ReadForeignNow != nil && !*req.ReadForeignNow && s.st.HandsWord != "" && s.st.OwnWordsThread == s.st.ThreadID && s.st.ForeignTurn != s.st.ActiveTurn
}

func (l *AssistantLoops) variableTool(ctx context.Context, s *loopSession, req loopv1.ActRequest) ports.ToolResult {
	deny := ports.ToolResult{Text: variableBlocked}
	args, err := loopv1.DecodeVariableArgs(req.Arguments)
	if err != nil {
		return ports.ToolResult{Text: "Use list or run with argv and distinct registry names."}
	}
	for _, word := range args.Argv {
		if l.Protected != nil && l.Protected.Contains([]byte(word)) {
			return deny
		}
	}
	req.Arguments, _ = json.Marshal(args)
	sum := sha256.Sum256(req.Arguments)
	digest := hex.EncodeToString(sum[:])
	s.mu.Lock()
	if args.Op == "run" && s.st.VariableSkillThread == s.st.ThreadID {
		s.mu.Unlock()
		return ports.ToolResult{Text: "This skill requires an authorized command. Use computer_task with the skill reference."}
	}
	input := l.variableInput(s, req, args.Op == "run")
	if input == nil || ctx.Err() != nil || (input.Kind == loopv1.KindChoice && (input.Choice == nil || input.Choice.QuestionID != s.st.VariableQuestion || s.st.VariableDigest != digest)) {
		s.mu.Unlock()
		return deny
	}
	if !cleanVariableTurn(s, req) {
		req.ReadForeign = new(true)
	}
	s.mu.Unlock()

	receipt, err := l.actTurn(ctx, s, req)
	if err != nil || receipt.Status != loopv1.ActApplied || (receipt.Replayed && receipt.Code != loopv1.VariablePrompt) || ctx.Err() != nil {
		return deny
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	input = l.variableInput(s, req, args.Op == "run")
	if input == nil || args.Op == "run" && s.st.VariableSkillThread == s.st.ThreadID {
		return deny
	}
	if args.Op == "list" {
		if receipt.Code != loopv1.VariablePermit || input.Kind == loopv1.KindChoice {
			return deny
		}
		return l.variableList()
	}
	switch receipt.Code {
	case loopv1.VariablePrompt:
		if receipt.MessageID == "" || input.Kind == loopv1.KindChoice {
			return deny
		}
		s.st.VariableQuestion, s.st.VariableDigest = receipt.MessageID, digest
		s.st.TurnVisible = true
		if l.save(s) != nil {
			return deny
		}
		return ports.ToolResult{Success: true, Text: "This run is waiting for the owner's press in this chat. Explain briefly in their language that outside text requires permission. Even a failed command's output counts as outside text, so a retry needs their approval. Do not retry now or ask another question."}
	case loopv1.VariableConfirmed:
		if input.Choice == nil || input.Choice.QuestionID != receipt.MessageID || receipt.MessageID == "" || s.st.VariableQuestion != receipt.MessageID || s.st.VariableDigest != digest || s.st.HandsWord == "" {
			return deny
		}
		s.st.VariableQuestion, s.st.VariableDigest = "", ""
	case loopv1.VariablePermit:
		if input.Kind == loopv1.KindChoice || !cleanVariableTurn(s, req) {
			return deny
		}
	default:
		return deny
	}
	out, _ := l.executeVariable(ctx, s, args, "")
	return out
}

func (l *AssistantLoops) variableList() ports.ToolResult {
	type entry struct {
		Name      string   `json:"name"`
		Purpose   string   `json:"purpose"`
		Kind      string   `json:"kind"`
		Addresses []string `json:"addresses"`
	}
	items, err := l.variables.List()
	if err != nil {
		return ports.ToolResult{Text: "The registry could not be read."}
	}
	out := make([]entry, 0, len(items))
	for _, item := range items {
		out = append(out, entry{item.Name, item.Purpose, item.Kind, append([]string{}, item.Addresses...)})
	}
	raw, _ := json.Marshal(out)
	return ports.ToolResult{Success: true, Text: string(raw)}
}

// executeVariable enters and leaves with the lock held. Closing access cancels the command and waits for this call to return.
// The second result is the nonzero exit code of a command that ran to its end.
func (l *AssistantLoops) executeVariable(ctx context.Context, s *loopSession, args loopv1.VariableArgs, dir string) (result ports.ToolResult, exitCode int) {
	deny := ports.ToolResult{Text: variableBlocked}
	until := l.variableUntil(s)
	if dir == "" && !s.st.Hands || s.variableCall != nil || s.st.VariableBoot != "" || until.IsZero() || ctx.Err() != nil {
		return deny, 0
	}
	if dir == "" {
		s.st.TurnHands = true
		s.markForeignTurn(s.st.ActiveTurn)
		s.pauseHandsForRead()
		if l.save(s) != nil {
			return deny, 0
		}
	}
	// A later grant must never extend a command already using the registry.
	ctx, cancel := context.WithDeadline(ctx, until)
	unwatch := l.cfg.Devices.WatchAccess(s.st.ConversationID, until, cancel)
	defer unwatch()
	if ctx.Err() != nil {
		cancel()
		return deny, 0
	}
	call := &variableCall{cancel: cancel, done: make(chan struct{})}
	if dir == "" {
		call.turn = s.st.ActiveTurn
	}
	s.variableCall = call
	defer func() {
		cancel()
		s.variableCall = nil
		close(call.done)
	}()
	values, addresses, err := l.variables.Resolve(args.Names)
	defer clear(values)
	if err != nil || len(values) != len(args.Names) || ctx.Err() != nil || !until.Equal(l.variableUntil(s)) {
		return deny, 0
	}
	// Persist only a boot identifier, never the command or its environment.
	// A crash between release and shutdown proof must keep revocation pending.
	s.st.VariableBoot = systemBootID()
	if s.st.VariableBoot == "" {
		s.st.VariableBoot = unknownBoot
	}
	if l.save(s) != nil {
		s.st.VariableBoot = ""
		return deny, 0
	}
	s.mu.Unlock()
	text, err := l.runVariable(ctx, args.Argv, dir, values, addresses)
	s.mu.Lock()
	var failed *variables.Failure
	if !errors.As(err, &failed) || !failed.StopUnconfirmed {
		s.st.VariableBoot = ""
		_ = l.save(s)
	}
	if !until.Equal(l.variableUntil(s)) || ctx.Err() != nil || dir == "" && call.turn != s.st.ActiveTurn {
		return deny, 0
	}
	switch {
	case failed != nil:
		return ports.ToolResult{Text: failed.Text() + variableFailedNote, Foreign: true}, failed.ExitCode
	case err != nil:
		return ports.ToolResult{Text: "The computer could not confirm the result of the isolated command. Check its effect before retrying." + variableFailedNote}, 0
	}
	if text == "" {
		text = "Command completed without output."
	}
	return ports.ToolResult{Success: true, Text: text, Foreign: true}, 0
}

// markPrivateRead also closes helpers issued earlier in this turn. A later
// confirmation may allow foreign text, but cannot undo a private read.
func (s *loopSession) markPrivateRead(turn string) {
	s.st.PrivateReadTurn = turn
	prefix := loopv1.ActionKey(s.st.ThreadID, turn, "")
	for key, proof := range s.variableParents {
		if strings.HasPrefix(key, prefix) {
			proof.privateRead = true
			s.variableParents[key] = proof
		}
	}
}

// NoteHelperPrivateRead closes the originating turn, including sibling helpers
// that may still be waiting for approval after the parent has finished.
func (l *AssistantLoops) NoteHelperPrivateRead(parent *orchv1.LoopParent) {
	if parent == nil || !l.VariablesReady() {
		return
	}
	thread, _, _ := strings.Cut(parent.ActionKey, ":")
	s := l.variableSession(parent, thread)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if turn := s.st.ActiveTurn; turn != "" && strings.HasPrefix(parent.ActionKey, loopv1.ActionKey(s.st.ThreadID, turn, "")) {
		s.markPrivateRead(turn)
	}
	for key, proof := range s.variableParents {
		if proof.task == parent.TaskID {
			proof.privateRead = true
			s.variableParents[key] = proof
		}
	}
}

// rememberVariableParent retains the precise owner instruction for a helper that can outlive its parent turn.
func (l *AssistantLoops) rememberVariableParent(s *loopSession, req loopv1.ActRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	input := l.variableInput(s, req, false)
	if input == nil || input.Kind == loopv1.KindChoice || len(req.CommandIDs) == 0 || !l.variableAccess(s) {
		return
	}
	for _, id := range req.CommandIDs {
		if privateInput(s.st.Inputs[id].Args.Input) {
			s.markPrivateRead(s.st.ActiveTurn)
			break
		}
	}
	last := req.CommandIDs[len(req.CommandIDs)-1]
	parent := s.st.Inputs[last].Args
	clean := cleanVariableTurn(s, req)
	native := s.st.Hands && parent.Manifest.Hands
	if !native {
		role := parent.Manifest.Role
		if role == nil || role.Grant == nil || role.BindingGeneration < 1 || role.Digest == "" || role.RevisionID == "" ||
			(parent.Input.Kind != loopv1.KindMessage && parent.Input.Kind != loopv1.KindAssignment) ||
			!slices.ContainsFunc(role.Grant.Tools, func(tool orchv1.PersonalRoleTool) bool { return len(tool.Variables) > 0 }) {
			return
		}
		// An ordinary role has a signed device grant for this exact chat and no native hands.
		clean = handsWord(parent.Input) != "" && req.ReadForeign != nil && !*req.ReadForeign && req.ReadForeignNow != nil && !*req.ReadForeignNow && s.st.OwnWordsThread == s.st.ThreadID && s.st.ForeignTurn != s.st.ActiveTurn
	}
	now := l.cfg.Now()
	if s.variableParents == nil {
		s.variableParents = map[string]variableParent{}
	}
	for key, parent := range s.variableParents {
		if !now.Before(parent.expires) {
			delete(s.variableParents, key)
		}
	}
	if len(s.variableParents) < 64 {
		s.variableParents[req.ActionKey] = variableParent{
			native: native, task: last, press: !clean || s.st.VariableSkillThread == s.st.ThreadID,
			privateRead: s.st.PrivateReadTurn == s.st.ActiveTurn, expires: now.Add(orchv1.ComputerJobLegMax),
		}
	}
}

// VariableRoleAccess checks the original conversation before asking the owner.
func (l *AssistantLoops) VariableRoleAccess(parent *orchv1.LoopParent) (eligible, press bool) {
	if !l.VariablesReady() || parent == nil || !parent.Valid() || !parent.Workspace {
		return false, true
	}
	thread, _, _ := strings.Cut(parent.ActionKey, ":")
	s := l.variableSession(parent, thread)
	if s == nil {
		return false, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return l.variableProof(s, parent, thread)
}

// An owner choice may replace the provider thread. The live proof stays on the original
// conversation session and is revoked when access closes.
func (l *AssistantLoops) variableSession(parent *orchv1.LoopParent, thread string) *loopSession {
	l.mu.Lock()
	s := l.threads[thread]
	l.mu.Unlock()
	if s != nil {
		return s
	}
	for _, candidate := range l.sessionSnapshot() {
		candidate.mu.Lock()
		proof, ok := candidate.variableParents[parent.ActionKey]
		candidate.mu.Unlock()
		if ok && proof.task == parent.TaskID {
			return candidate
		}
	}
	return nil
}

func (l *AssistantLoops) variableProof(s *loopSession, parent *orchv1.LoopParent, thread string) (eligible, press bool) {
	proof := s.variableParents[parent.ActionKey]
	eligible = (!proof.native || s.st.Hands) && proof.task == parent.TaskID && l.cfg.Now().Before(proof.expires) && l.variableAccess(s)
	return eligible, proof.press || s.st.VariableSkillThread == thread || s.st.ThreadID != thread || s.st.OwnWordsThread != thread
}

// RunVariableRole runs an authorized personal helper tool with the same device access as its owner turn.
func (l *AssistantLoops) RunVariableRole(ctx context.Context, parent *orchv1.LoopParent, folder string, argv, names []string) ports.PersonalRoleToolResult {
	deny := ports.PersonalRoleToolResult{Code: "tool_refused", Message: variableBlocked}
	if !l.VariablesReady() || parent == nil || !parent.Valid() || !parent.Workspace || !filepath.IsAbs(folder) {
		return deny
	}
	args, err := variableRoleArgs(argv, names)
	if err != nil {
		return deny
	}
	thread, _, _ := strings.Cut(parent.ActionKey, ":")
	s := l.variableSession(parent, thread)
	if s == nil {
		return deny
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	eligible, press := l.variableProof(s, parent, thread)
	foreign, _ := ctx.Value(variableReadKey{}).(bool)
	approved, _ := ctx.Value(variableApprovedKey{}).(bool)
	if !eligible || (press || foreign) && !approved {
		return deny
	}
	proof := s.variableParents[parent.ActionKey]
	proof.press = true
	s.variableParents[parent.ActionKey] = proof
	if args.Argv[0] == "workcore" {
		if proof.privateRead {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: privateDemandRefused}
		}
		args.Names, err = demandNames(l.variables)
		if err != nil {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: err.Error()}
		}
	}
	result, exit := l.executeVariable(ctx, s, args, folder)
	if exit != 0 {
		return ports.PersonalRoleToolResult{Output: result.Text, ExitCode: exit}
	}
	if !result.Success || (args.Argv[0] == "workcore" && strings.HasPrefix(result.Text, "Wordstat request failed. ")) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: result.Text}
	}
	return ports.PersonalRoleToolResult{Output: result.Text}
}
