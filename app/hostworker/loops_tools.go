package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/githubv1"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// loopTools are the dynamic tools of an assistant thread (IMPL-083 F1): the agent speaks and acts only through them; the host
// serves each call by asking Messenger through Orchestrator.
func loopTools() []ports.DynamicTool {
	schema := func(s string) json.RawMessage { return json.RawMessage(s) }
	return []ports.DynamicTool{
		{
			Name: loopv1.ToolSay,
			Description: "Send a message to the people of this conversation. It is the only way they see your words. The message is " +
				"checked as the chat shows it; when it is refused, fix what the answer names and send again.",
			InputSchema: schema(`{"type":"object","additionalProperties":false,"required":["text"],"properties":{"sheet":` + loopv1.SaySheetSchema + `,"text":{"type":"string","description":"The message in markdown."},"replyTo":{"type":"integer","description":"The bracket number [N] of a message you answer with a quote; omit it for a plain message (in a personal chat the person's messages are all yours)."},"emotion":{"type":"string","enum":["neutral","warm","glad","amused","proud","concerned","sympathetic","apologetic","firm","annoyed","sad","curious","excited"],"description":"How you feel in this message."},"intensity":{"type":"integer","minimum":0,"maximum":3,"description":"0 shows nothing, 3 is strong."},"notifyOnReaction":{"type":"boolean","description":"True to get one more turn when people react to this message."}}}`),
		},
		{
			Name:        loopv1.ToolReact,
			Description: "Put a single emoji reaction on a person's message [N], or remove yours with an empty emoji. A reaction can be your whole answer.",
			InputSchema: schema(`{"type":"object","additionalProperties":false,"required":["position"],"properties":{"position":{"type":"integer","description":"The bracket number of a person's message."},"emoji":{"type":"string","description":"One emoji; empty removes your reaction."}}}`),
		},
		{
			Name: loopv1.ToolMood,
			Description: "Keep or clear your own short note about how you are in this conversation (position 0) or about one person " +
				"(position of any message of theirs). You decide how long a feeling lasts.",
			InputSchema: schema(`{"type":"object","additionalProperties":false,"required":["op"],"properties":{"op":{"type":"string","enum":["set","clear"]},"position":{"type":"integer"},"note":{"type":"string"}}}`),
		},
		{
			Name: loopv1.ToolRemember,
			Description: "Keep notes about the owner for later conversations: decisions, preferences, corrections, facts. Operations: " +
				`{"op":"add","text":...,"sourcePosition":N}, {"op":"revise","id":...,"text":...,"sourcePosition":N}, {"op":"delete","id":...}.`,
			InputSchema: schema(`{"type":"object","additionalProperties":false,"required":["ops"],"properties":{"ops":{"type":"array","items":{"type":"object","properties":{"op":{"type":"string","enum":["add","revise","delete"]},"id":{"type":"string"},"text":{"type":"string"},"sourcePosition":{"type":"integer"}},"required":["op"]}}}}`),
		},
		{
			Name: loopv1.ToolAssignments,
			Description: "Take on, change or finish work that lasts beyond this moment, and plan your own next look at it. Operations: " +
				`{"op":"create","title":...,"understanding":...,"nextCheckAt":RFC3339|null,"everyMinutes":N|null,"telegramPeer"?:"user:<id>","telegramUntil"?:RFC3339}, ` +
				`{"op":"update","id":...,"title"?,"understanding"?,"checkpoint"?,"nextCheckAt"?,"everyMinutes"?,"telegramPeer"?,"telegramUntil"?}, {"op":"finish","id":...,"outcome":...}. ` +
				"telegramPeer keeps a Telegram correspondence: the owner's computer wakes you on each new incoming message of that chat; telegramUntil (RFC 3339, \"\" removes it) ends it at a time limit.",
			InputSchema: schema(`{"type":"object","additionalProperties":false,"required":["ops"],"properties":{"ops":{"type":"array","items":{"type":"object","properties":{"op":{"type":"string","enum":["create","update","finish"]}},"required":["op"]}}}}`),
		},
	}
}

// loopThreadFresh reports whether the input needs a new thread: the session has none, or the frozen manifest, the generation, the
// erasure mark, the protected mode or the executor changed, or the input opens a new thread by its own mark. A run that writes to another
// person does not go on in a thread that knows the card of the owner or their computer.
func loopThreadFresh(state loopState, args loopv1.InputArgs) bool {
	return state.ThreadID == "" || state.VariableSkillThread == state.ThreadID || state.Digest != args.Manifest.Digest || state.Generation != args.Manifest.Generation ||
		state.Hands != args.Manifest.Hands || state.Erased != args.Input.Erased || !state.Protected || executorOf(state.Executor) != executorOf(args.Manifest.Executor) ||
		strings.HasPrefix(args.Input.Bootstrap, loopNewThreadMark) || state.ComputerSkills && args.Input.TelegramScope != "" || state.OwnerCard && args.Input.WithoutCard
}

// toolCall serves one dynamic tool call of a thread: say is checked here first; every call goes to Messenger under the action key
// of the server's thread, turn and call ids, so a repeat applies nothing twice.
func (l *AssistantLoops) toolCall(ctx context.Context, call ports.ToolCall) ports.ToolResult {
	l.mu.Lock()
	s := l.threads[call.ThreadID]
	l.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		s.calledTurn = call.TurnID
		if call.SearchedNow && s.st.ThreadID == call.ThreadID {
			s.markForeignTurn(call.TurnID)
			if err := l.save(s); err != nil {
				s.mu.Unlock()
				return ports.ToolResult{Text: "This computer could not keep its notes. Try again."}
			}
		}
		s.mu.Unlock()
	}
	var serviceID string
	out := l.serveTool(ctx, call, &serviceID)
	readFile := call.Tool == loopv1.ToolReadAttachment || call.Tool == loopv1.ToolTranscribeAudio
	ownFiles := out.Success && (call.Tool == loopv1.ToolComputerTask || readFile)
	if (!out.Foreign && !ownFiles) || s == nil {
		return out
	}
	// The mark is on the disk before the model reads the words: a restart must not forget it (D-227 item 4).
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.ThreadID != call.ThreadID || s.st.ActiveTurn != call.TurnID {
		return ports.ToolResult{Text: "This turn is over; nothing was done."}
	}
	if (out.Success && readFile) || (out.Foreign && call.Tool == loopv1.ToolMail) {
		s.markPrivateRead(call.TurnID)
	}
	if ownFiles {
		s.st.OwnFilesTurn = call.TurnID
	}
	if out.Foreign {
		s.markForeignSource(call.TurnID, serviceID)
	}
	if out.Foreign && call.Tool != loopv1.ToolComputerTask {
		// A helper tells what its own commands saw on this computer, as the output of a native call does: the owner's word still stands.
		s.pauseHandsForRead()
	}
	if err := l.save(s); err != nil {
		return ports.ToolResult{Text: "This computer could not keep its notes, so the answer is not shown. Try again."}
	}
	return out
}

// markForeignTurn records a read for the session and for the current turn. The caller holds s.mu.
func (s *loopSession) markForeignTurn(turn string) bool {
	return s.markForeignSource(turn, "")
}

// markForeignSource keeps a connection only while it is the sole source of foreign data in this turn. The caller holds s.mu.
func (s *loopSession) markForeignSource(turn, serviceID string) bool {
	changed := s.st.OwnWordsThread != ""
	s.st.OwnWordsThread = ""
	if turn == "" || s.st.ActiveTurn != "" && s.st.ActiveTurn != turn {
		return changed
	}
	if s.st.ForeignTurn != turn {
		s.st.ForeignTurn, s.st.ForeignServiceID = turn, serviceID
		return true
	}
	if s.st.ForeignServiceID != "" && s.st.ForeignServiceID != serviceID {
		s.st.ForeignServiceID = ""
		return true
	}
	return changed
}

// webSearchTool reports the hosted web search of a provider, by the names Codex and Claude give it.
func webSearchTool(tool string) bool {
	return tool == ports.WebSearchTool || tool == "WebSearch" || tool == "WebFetch"
}

// foreignTool classifies reads unless Core confirms the recording is the owner's. The names of chats are not counted: the assistant
// needs them to find whom the owner means.
func foreignTool(tool string) bool {
	switch tool {
	case loopv1.ToolTelegramHistory, loopv1.ToolTelegramSearch, loopv1.ToolTelegramDownloadMedia, loopv1.ToolGitHub, loopv1.ToolReadAttachment:
		return true
	}
	return false
}

// serveTool serves one call; toolCall keeps what its answer makes of the thread.
func (l *AssistantLoops) serveTool(ctx context.Context, call ports.ToolCall, serviceID *string) ports.ToolResult {
	l.mu.Lock()
	s := l.threads[call.ThreadID]
	l.mu.Unlock()
	if s == nil || call.CallID == "" || call.TurnID == "" || len(call.Arguments) > loopv1.MaxArgumentsBytes {
		return ports.ToolResult{Text: "This conversation is not open on this computer."}
	}
	switch call.Tool {
	case loopv1.ToolGitHub, loopv1.ToolSay, loopv1.ToolReact, loopv1.ToolMood, loopv1.ToolRemember, loopv1.ToolAssignments,
		loopv1.ToolRichCheck, loopv1.ToolListResources, loopv1.ToolReadMessage, loopv1.ToolReadAttachment, loopv1.ToolTranscribeAudio, loopv1.ToolComputerTask,
		loopv1.ToolAssignmentNotice, loopv1.ToolSkillsSearch, loopv1.ToolSkillRead, loopv1.ToolGenerateImage, loopv1.ToolTeamWork, loopv1.ToolCalendar, loopv1.ToolMail, loopv1.ToolSearchChat,
		loopv1.ToolPersonCard, loopv1.ToolBreans, loopv1.ToolService, loopv1.ToolVariables:
	default:
		if !loopv1.IsTelegramTool(call.Tool) {
			return ports.ToolResult{Text: "Unknown tool."}
		}
	}
	if call.Tool == loopv1.ToolSay {
		tried := func() {
			s.mu.Lock()
			s.sayTried = call.TurnID
			s.mu.Unlock()
		}
		var args loopv1.SayArgs
		if json.Unmarshal(call.Arguments, &args) != nil || strings.TrimSpace(args.Text) == "" {
			tried()
			return ports.ToolResult{Text: "Not sent: give the message in text."}
		}
		if l.cfg.Check != nil {
			if remarks := l.cfg.Check(args.Text); len(remarks) > 0 {
				tried()
				return ports.ToolResult{Text: "Not sent. Fix: " + strings.Join(remarks, "; ")}
			}
		}
	}
	s.mu.Lock()
	if call.TurnID != s.st.ActiveTurn {
		// A call that outlived its turn acts on nothing: the inputs the turn took are settled (review F04, round 3).
		s.mu.Unlock()
		return ports.ToolResult{Text: "This turn is over; nothing was done."}
	}
	inputs := s.took(s.st.TurnInputs)
	if len(inputs) == 0 {
		s.mu.Unlock()
		return ports.ToolResult{Text: "This turn is over; nothing was done."}
	}
	first := s.st.Inputs[firstOf(inputs)]
	extended := call.Tool == loopv1.ToolVariables || loopv1.IsReadText(call.Tool) || call.Tool == loopv1.ToolRichCheck || call.Tool == loopv1.ToolComputerTask || call.Tool == loopv1.ToolAssignmentNotice ||
		loopv1.IsTelegramTool(call.Tool) || loopv1.IsSkillTool(call.Tool) || call.Tool == loopv1.ToolGenerateImage || call.Tool == loopv1.ToolTeamWork || call.Tool == loopv1.ToolCalendar || call.Tool == loopv1.ToolMail ||
		call.Tool == loopv1.ToolSearchChat || call.Tool == loopv1.ToolBreans || call.Tool == loopv1.ToolService
	if extended && (first == nil || l.cfg.System && (call.Tool == loopv1.ToolComputerTask || loopv1.IsTelegramTool(call.Tool)) ||
		!slices.ContainsFunc(first.Args.Manifest.Tools, func(t loopv1.ManifestTool) bool { return t.Name == call.Tool })) {
		s.mu.Unlock()
		return ports.ToolResult{Text: "This tool is unavailable in this turn."}
	}
	// Any input of a run of a Telegram dialog bounds the whole turn: its words are another person's (D-194 item 2).
	var run telegramRunScope
	for _, id := range inputs {
		if in := s.st.Inputs[id]; in != nil && in.Args.Input.TelegramScope != "" {
			x := in.Args.Input
			run = telegramRunScope{peer: x.TelegramScope, account: x.TelegramAccount, until: x.TelegramUntil, assignment: x.TelegramAssignment, generation: x.TelegramGeneration}
			break
		}
	}
	scope := run.peer
	if scope != "" && call.Tool == loopv1.ToolService {
		s.mu.Unlock()
		return ports.ToolResult{Text: "Connected services are unavailable during a Telegram correspondence."}
	}
	if refusal := telegramScopeRefusal(call, scope); refusal != "" {
		s.mu.Unlock()
		return ports.ToolResult{Text: refusal}
	}
	if call.Tool == loopv1.ToolAssignmentNotice && (first.Args.Input.Assignment == nil || first.Args.Input.Kind != loopv1.KindWatch) {
		s.mu.Unlock()
		return ports.ToolResult{Text: "A finding can only be published by its watch."}
	}
	req, err := s.toolRequest(call, inputs)
	if err != nil {
		s.mu.Unlock()
		return ports.ToolResult{Text: "The product did not admit this tool call."}
	}
	ctx, span := otel.Tracer("hostworker").Start(loopTrace(ctx, req.Trace), "assistant loop tool", trace.WithAttributes(
		attribute.String("command_id", loopActionOrigin(req.Kind, inputs)), attribute.String("thread_id", call.ThreadID),
		attribute.String("turn_id", call.TurnID), attribute.String("call_id", call.CallID), attribute.String("tool", call.Tool),
	))
	defer span.End()
	if call.Tool == loopv1.ToolVariables {
		s.mu.Unlock()
		return l.variableTool(ctx, s, req)
	}
	if loopv1.IsReadText(call.Tool) {
		s.mu.Unlock()
		out := l.textRead(ctx, s, req, call)
		if !out.Success || call.Tool != loopv1.ToolReadAttachment {
			out.Foreign = out.Foreign || foreignTool(call.Tool)
		}
		return out
	}
	if loopv1.IsSkillTool(call.Tool) {
		s.mu.Unlock()
		return l.skillCall(ctx, req, call, run.peer != "")
	}
	if loopv1.IsTelegramTool(call.Tool) {
		s.mu.Unlock()
		if run.until != nil && !l.cfg.Now().Before(*run.until) {
			return ports.ToolResult{Text: "The time limit the owner set for this correspondence has passed, so nothing was read or sent. Finish the assignment and tell the owner how it went."}
		}
		out := l.telegramCall(ctx, req, call, run)
		out.Foreign = out.Success && foreignTool(call.Tool)
		return out
	}
	if call.Tool == loopv1.ToolRichCheck {
		s.mu.Unlock()
		var args struct{ Markdown string }
		if json.Unmarshal(call.Arguments, &args) != nil || strings.TrimSpace(args.Markdown) == "" || l.cfg.Check == nil {
			return ports.ToolResult{Text: "Rich format check is unavailable for this input."}
		}
		if remarks := l.cfg.Check(args.Markdown); len(remarks) != 0 {
			return ports.ToolResult{Text: strings.Join(remarks, "\n")}
		}
		return ports.ToolResult{Success: true, Text: "The rich format check passed."}
	}
	visibleCall := call.Tool == loopv1.ToolSay || call.Tool == loopv1.ToolReact || call.Tool == loopv1.ToolAssignmentNotice || call.Tool == loopv1.ToolGenerateImage
	if visibleCall {
		// Counted before the call leaves: while its answer is out, or when it is lost, the turn's final text is not published
		// (review F07); a definite refusal is not a visible action (review R2-03).
		s.st.TurnPending++
		_ = l.save(s)
	}
	s.mu.Unlock()
	if call.Tool == loopv1.ToolComputerTask {
		if refusal := s.withSkillReads(&req); refusal != "" {
			return ports.ToolResult{Text: refusal}
		}
		var args loopv1.ComputerTaskArgs
		if err := json.Unmarshal(req.Arguments, &args); err != nil {
			return ports.ToolResult{Text: "Invalid computer task arguments."}
		}
		if args.Op == loopv1.ComputerOpStart || args.Op == loopv1.ComputerOpContinue {
			l.rememberVariableParent(s, req)
		}
		receipt, err := l.runComputerTool(ctx, req, args.Op, 10*time.Second, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.st.ActiveTurn == call.TurnID && s.interrupting != call.TurnID
		})
		if err != nil || receipt.ValidateFor(req) != nil {
			return computerToolUnavailable(args.Op, err)
		}
		span.SetAttributes(attribute.String("helper_task_id", receipt.HelperTaskID), attribute.String("helper_status", receipt.HelperStatus),
			attribute.String("result_message_id", receipt.MessageID), attribute.String("refusal_code", receipt.Code))
		return helperToolResult(receipt)
	}
	if call.Tool == loopv1.ToolAssignments && !l.cfg.System && namesTelegramPeer(req.Arguments) {
		req.TelegramAccount = l.telegram.Account(ctx)
	}
	var receipt loopv1.ActReceipt
	if call.Tool == loopv1.ToolService {
		receipt, err = l.serviceTurn(ctx, s, req)
	} else {
		receipt, err = l.actTurn(ctx, s, req)
	}
	refused := actRefused(err)
	// A refusal receipt is a definite refusal too (reply_not_visible, for example): Messenger answered and applied nothing (IMPL-087 R4-04).
	// The model still reads the receipt's own text below, which says how to fix the call.
	receiptRefused := err == nil && receipt.Status == loopv1.ActRefused
	if visibleCall {
		s.mu.Lock()
		if call.TurnID == s.st.ActiveTurn {
			s.st.TurnPending = max(0, s.st.TurnPending-1)
			// A definite refusal of the server is no visible action: nothing reached the person (IMPL-087 live r3). An unconfirmed call
			// may have reached them, so it counts.
			if err != nil && !refused || receipt.Status == loopv1.ActApplied {
				s.st.TurnVisible = true
			}
			if refused || receiptRefused {
				s.replyRefused = call.TurnID
			}
			_ = l.save(s)
		}
		s.mu.Unlock()
	}
	if refused {
		return ports.ToolResult{Text: "The product refused this action; it did not happen. If the turn still has something to say, say it again once."}
	}
	if err != nil {
		return ports.ToolResult{Text: "The product did not confirm this action; it may not have happened. Do not repeat it blindly: check the conversation first."}
	}
	applied := receipt.Status == loopv1.ActApplied
	if applied && call.Tool == loopv1.ToolSay {
		s.mu.Lock()
		if in := s.st.Inputs[firstOf(s.st.TurnInputs)]; in != nil && call.TurnID == s.st.ActiveTurn && in.Stages.FirstSayMS == 0 {
			in.Stages.FirstSayMS = l.sinceTaken(in)
			_ = l.save(s)
		}
		s.mu.Unlock()
	}
	text := receipt.Text
	if call.Tool == loopv1.ToolAssignmentNotice && !receipt.RetryAt.IsZero() {
		text = strings.TrimSpace(text + " Next eligible time: " + receipt.RetryAt.UTC().Format(time.RFC3339))
	}
	if len(receipt.Remarks) > 0 {
		text = strings.TrimSpace(text + " Fix: " + strings.Join(receipt.Remarks, "; "))
	}
	if text == "" {
		text = receipt.Status
	}
	if applied && call.Tool == loopv1.ToolService {
		*serviceID = receipt.ForeignServiceID
	}
	return ports.ToolResult{Success: applied, Text: text, Foreign: receipt.Foreign}
}

// toolRequest freezes the scope of a call before it leaves the session lock.
func (s *loopSession) toolRequest(call ports.ToolCall, inputs []string) (loopv1.ActRequest, error) {
	req := loopv1.ActRequest{
		Header:    wire.V1(),
		SessionID: s.key, ConversationID: s.st.ConversationID, AgentID: s.st.AgentID, CommandIDs: inputs,
		ActionKey: loopv1.ActionKey(call.ThreadID, call.TurnID, call.CallID), Tool: call.Tool, Arguments: call.Arguments, Kind: s.st.TurnKind,
	}
	foreign := call.Searched || s.st.OwnWordsThread == "" || s.st.OwnWordsThread != s.st.ThreadID
	req.ReadForeign = &foreign
	first := s.st.Inputs[firstOf(inputs)]
	foreignContext := call.SearchedNow
	if first != nil {
		manifest := first.Args.Manifest
		foreignContext = foreignContext || wire.APIExecutor(manifest.Executor) && manifest.WebSearch ||
			first.ForeignContext && first.ThreadID == call.ThreadID && (first.TurnID == "" || first.TurnID == call.TurnID)
	}
	foreignNow := foreignContext || call.TurnID != "" && s.st.ForeignTurn == call.TurnID
	req.ReadForeignNow = &foreignNow
	if req.Tool == loopv1.ToolService {
		if foreignNow && !foreignContext {
			req.ForeignServiceID = s.st.ForeignServiceID
		}
		req.ReadOwnFiles = s.st.TurnHands || call.TurnID != "" && s.st.OwnFilesTurn == call.TurnID
	}
	if req.Tool == loopv1.ToolAssignments {
		req.OwnWord = s.st.HandsWord != ""
	}
	if origin := s.st.Inputs[loopActionOrigin(req.Kind, inputs)]; origin != nil {
		req.Trace = origin.Args.Trace
	}
	if req.Tool == loopv1.ToolComputerTask {
		if first == nil {
			return loopv1.ActRequest{}, loopv1.ErrInvalid
		}
		if err := req.BindHelperTextLimits(first.Args.Manifest); err != nil {
			return loopv1.ActRequest{}, err
		}
	}
	return req, nil
}

// loopActionOrigin is the confirmed input that supplies the call's authority.
func loopActionOrigin(kind string, inputs []string) string {
	if kind == loopv1.KindReaction || len(inputs) == 0 {
		return firstOf(inputs)
	}
	return inputs[len(inputs)-1]
}

var errComputerStartUnknown = errors.New("computer task start outcome unknown")

// runComputerTool replays an ambiguous start with the frozen request until Messenger returns the child or refuses the action.
func (l *AssistantLoops) runComputerTool(ctx context.Context, req loopv1.ActRequest, op string, wait time.Duration, active func() bool) (loopv1.ActReceipt, error) {
	if op != loopv1.ComputerOpStart {
		call, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		return l.act(call, req)
	}
	possiblyApplied := false
	for ctx.Err() == nil && active() {
		call, cancel := context.WithTimeout(ctx, wait)
		receipt, err := l.cfg.Link.Act(call, req)
		cancel()
		switch {
		case err == nil && receipt.ValidateFor(req) == nil:
			switch {
			case receipt.Status == loopv1.ActApplied:
				return receipt, nil
			case receipt.Status == loopv1.ActRefused && receipt.Code != "turn_unknown":
				if possiblyApplied {
					return loopv1.ActReceipt{}, errComputerStartUnknown
				}
				return receipt, nil
			}
		case computerToolRefused(err):
			if possiblyApplied || wire.CodeOf(err) == wire.CodeIdempotencyConflict {
				err = errors.Join(errComputerStartUnknown, err)
			}
			return loopv1.ActReceipt{}, err
		default:
			possiblyApplied = true
		}
		select {
		case <-ctx.Done():
			return loopv1.ActReceipt{}, errors.Join(errComputerStartUnknown, ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
	return loopv1.ActReceipt{}, errors.Join(errComputerStartUnknown, ctx.Err())
}

func computerToolRefused(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodeInvalidRequest, wire.CodeForbidden, wire.CodeUnauthenticated, wire.CodeIdempotencyConflict, wire.CodeNotFound, wire.CodeUnsupportedContract:
		return true
	}
	return false
}

func computerToolUnavailable(op string, err error) ports.ToolResult {
	if op == loopv1.ComputerOpStatus {
		if computerToolRefused(err) {
			return ports.ToolResult{Text: "That computer task's status is unavailable to this turn. Its outcome is unconfirmed."}
		}
		return ports.ToolResult{Text: "The status check could not be confirmed. Check this same task again before asking for a new one."}
	}
	if !errors.Is(err, errComputerStartUnknown) {
		switch wire.CodeOf(err) {
		case wire.CodeForbidden, wire.CodeUnauthenticated:
			return ports.ToolResult{Text: "This turn lacks permission to start the computer task. Use the other capabilities available here."}
		case wire.CodeInvalidRequest:
			return ports.ToolResult{Text: "The computer task arguments were refused. Check the tool's requirements."}
		case wire.CodeNotFound:
			return ports.ToolResult{Text: "The conversation or input for this computer task was not found."}
		case wire.CodeUnsupportedContract:
			return ports.ToolResult{Text: "This server and computer do not support the same computer-task version."}
		}
	}
	return ports.ToolResult{Text: "The start may have reached the computer. Do not start it again; look for its result in this chat."}
}

func helperToolResult(receipt loopv1.ActReceipt) ports.ToolResult {
	summary, _ := orch.SanitizeImageText(receipt.Text)
	out, _ := json.Marshal(struct {
		TaskID   string   `json:"helperTaskId,omitempty"`
		Status   string   `json:"helperStatus,omitempty"`
		Text     string   `json:"text"`
		Code     string   `json:"code,omitempty"`
		Reason   string   `json:"reason,omitempty"`
		Message  string   `json:"resultMessageId,omitempty"`
		Position int64    `json:"resultMessagePosition,omitempty"`
		Barrier  string   `json:"barrierReason,omitempty"`
		Receipts []string `json:"receiptIds,omitempty"`
	}{receipt.HelperTaskID, receipt.HelperStatus, summary, receipt.Code, receipt.Reason, receipt.MessageID, receipt.Position, receipt.BarrierReason, receipt.ReceiptIDs})
	report := receipt.HelperStatus == loopv1.HelperCompleted || receipt.HelperStatus == loopv1.HelperDelivering
	return ports.ToolResult{
		Success: receipt.Status == loopv1.ActApplied, Text: string(out),
		Foreign: receipt.Foreign || report && loopv1.HelperForeign(receipt.HelperReadForeign),
	}
}

func (l *AssistantLoops) textRead(ctx context.Context, s *loopSession, req loopv1.ActRequest, call ports.ToolCall) ports.ToolResult {
	link, ok := l.cfg.Link.(ports.LoopBarrierLink)
	if !ok {
		return ports.ToolResult{Text: "Text reads are unavailable on this computer."}
	}
	var selected struct {
		MessageID      string `json:"messageId"`
		MediaID        string `json:"mediaId"`
		Revision       int64  `json:"revision"`
		Cursor         int    `json:"cursor"`
		Limit          int    `json:"limit"`
		Representation string `json:"representation"`
	}
	var github *githubv1.Selection
	var dst any = &selected
	if call.Tool == loopv1.ToolGitHub {
		github = &githubv1.Selection{}
		dst = github
	}
	decoder := json.NewDecoder(strings.NewReader(string(call.Arguments)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil || !json.Valid(call.Arguments) {
		return ports.ToolResult{Text: "Invalid text read arguments."}
	}
	in := loopv1.ReadRequest{
		GitHub: github,
		Header: wire.V1(), SessionID: req.SessionID, ConversationID: req.ConversationID, AgentID: req.AgentID,
		ThreadID: call.ThreadID, TurnID: call.TurnID, CommandIDs: req.CommandIDs, ActionKey: req.ActionKey, Tool: call.Tool,
		Call: toolv1.Call{
			CallID: call.CallID, Operation: call.Tool, MessageID: selected.MessageID, MediaID: selected.MediaID,
			Revision: selected.Revision, Cursor: selected.Cursor, Limit: selected.Limit, Representation: selected.Representation,
		},
	}
	if err := in.Validate(); err != nil {
		return ports.ToolResult{Text: "Invalid text read arguments."}
	}
	var response toolv1.Response
	var err error
	if call.Tool == loopv1.ToolTranscribeAudio {
		read := func(ctx context.Context, recheck bool) (toolv1.Result, error) {
			request := in
			request.Call.Recheck = recheck
			reply, err := link.Read(ctx, request)
			if err != nil {
				return toolv1.Result{}, err
			}
			return reply.Result, loopv1.ValidateReadResponse(reply)
		}
		key := voiceSource{selected.MessageID, selected.MediaID, selected.Revision}
		response.Result, err = s.voices.transcribe(ctx, l.ctx, l.speech, key, read)
		response.Foreign = response.Result.Voice != nil && !response.Result.Voice.Own && response.Result.Voice.State == "ready"
	} else {
		response, err = link.Read(ctx, in)
		if call.Tool == loopv1.ToolReadAttachment && (response.Result.Voice == nil || !response.Result.Voice.Own) {
			response.Foreign = true
		}
	}
	if err != nil || loopv1.ValidateReadResponse(response) != nil {
		return ports.ToolResult{Text: "The product did not confirm this text read."}
	}
	content, _ := orch.SanitizeImageText(string(response.Result.Data))
	response.Result.Data = nil
	result, err := json.Marshal(struct {
		toolv1.Result
		Content string `json:"content,omitempty"`
	}{response.Result, content})
	if err != nil {
		return ports.ToolResult{Text: "The product returned an invalid text read."}
	}
	result, _, err = orch.SanitizeImageJSON(result)
	if err != nil {
		return ports.ToolResult{Text: "The product returned an invalid text read."}
	}
	return ports.ToolResult{Success: response.Result.Reason == "" || (call.Tool == loopv1.ToolReadAttachment || call.Tool == loopv1.ToolTranscribeAudio) && (response.Result.Status == "partial" || response.Result.Status == "full"), Text: string(result), Foreign: response.Foreign}
}

// loopTurnUnknownTries bounds the repeats of an action Messenger refused because it does not yet know the turn of its inputs: the
// relay of the inputs' progress is behind the action by a moment.
const loopTurnUnknownTries = 10

// actRefused reports whether err is a definite refusal of the server: the Orchestrator or Messenger refused the action as forbidden or did
// not find its inputs, so it did not happen. Any other error leaves the outcome unknown.
func actRefused(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodeForbidden, wire.CodeNotFound:
		return true
	}
	return false
}

// serviceActive binds every transport retry and poll to the uninterrupted turn that created its key.
func (l *AssistantLoops) serviceActive(req loopv1.ActRequest) bool {
	l.mu.Lock()
	s := l.sessions[req.SessionID]
	l.mu.Unlock()
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.st.ActiveTurn
	return turn != "" && strings.HasPrefix(req.ActionKey, loopv1.ActionKey(s.st.ThreadID, turn, "")) &&
		s.interrupting != turn && s.handsEnding != turn && !s.handsStopping && s.st.HandsStop == ""
}

// serviceTurn keeps the original authority and key while Messenger is waiting for the connected service.
func (l *AssistantLoops) serviceTurn(ctx context.Context, s *loopSession, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	for {
		receipt, err := l.actTurn(ctx, s, req)
		if !l.serviceActive(req) {
			return loopv1.ActReceipt{}, context.Canceled
		}
		if err != nil || receipt.Status != loopv1.ActWorking {
			return receipt, err
		}
		select {
		case <-ctx.Done():
			return loopv1.ActReceipt{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// actTurn sends one action of the active turn of s. An action of a turn carried to the next login (IMPL-087 liveRequeue) can reach Messenger
// before the report that names its new turn: Messenger then knows the earlier turn and refuses the action as forbidden. The report is sent
// again and the action repeated under the same key a few times, as for a turn Messenger does not know yet (IMPL-087 live r3).
func (l *AssistantLoops) actTurn(ctx context.Context, s *loopSession, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	receipt, err := l.act(ctx, req)
	for try := 0; try < loopCarriedTries && actRefused(err) && s.carried(req.CommandIDs); try++ {
		s.pokeReports()
		select {
		case <-ctx.Done():
			return receipt, err
		case <-time.After(300 * time.Millisecond):
		}
		receipt, err = l.actOnce(ctx, req)
	}
	if actRefused(err) {
		// The key names the thread and turn the host acted under; Messenger logs the ones it knows under the same key (IMPL-087 live r4).
		l.cfg.Log.WarnContext(ctx, "loop act refused", slog.String("session", req.SessionID), slog.String("tool", req.Tool),
			slog.String("key", req.ActionKey), slog.String("command", firstOf(req.CommandIDs)), slog.Bool("carried", s.carried(req.CommandIDs)), slog.Any("error", err))
	}
	return receipt, err
}

// loopCarriedTries bounds the repeats of an action of a carried turn that Messenger refused while it still knew the earlier turn.
const loopCarriedTries = 5

// carried reports whether the first of the inputs went back to the queue for another login at least once (IMPL-087 liveRequeue).
func (s *loopSession) carried(ids []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.st.Inputs[firstOf(ids)]
	return in != nil && in.LoginRetries > 0
}

// act sends one action, retrying a failed transport, and a refusal for a turn Messenger does not know yet, under the same key.
func (l *AssistantLoops) act(ctx context.Context, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	for range loopTurnUnknownTries {
		receipt, err := l.actOnce(ctx, req)
		if err != nil || receipt.Status != loopv1.ActRefused || receipt.Code != "turn_unknown" {
			return receipt, err
		}
		select {
		case <-ctx.Done():
			return receipt, nil
		case <-time.After(300 * time.Millisecond):
		}
	}
	return l.actOnce(ctx, req)
}

// actOnce sends one action, retrying a failed transport under the same key.
func (l *AssistantLoops) actOnce(ctx context.Context, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	if l.Protected != nil && l.Protected.Contains(req.Arguments) {
		return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "protected_variable", Text: "The message or action contains a protected value. Replace it with the variable name."}, nil
	}
	var last error
	for attempt := range loopActTries {
		if req.Tool == loopv1.ToolService && !l.serviceActive(req) {
			return loopv1.ActReceipt{}, context.Canceled
		}
		if err := ctx.Err(); err != nil {
			last = errors.Join(last, err)
			break
		}
		receipt, err := l.cfg.Link.Act(ctx, req)
		if err == nil {
			return receipt, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
		l.cfg.Log.WarnContext(ctx, "loop act retry", slog.String("session", req.SessionID), slog.String("tool", req.Tool), slog.String("key", req.ActionKey), slog.Any("error", err))
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
		}
	}
	return loopv1.ActReceipt{}, errors.Join(errors.New("loop act not confirmed"), last)
}
