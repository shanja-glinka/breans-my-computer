package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The run of the tool of a role an agent called (IMPL-070 B5a, D-129). The work core of the owner's computer is the one place
// that decides: it finds the role from the attempt the host bound, never from what the model wrote; finds the tool of that role
// by name; runs it only when the owner allowed the exact command on this computer; and returns bounded text or a typed image
// to the local agent. The journal of the Work gets the fact and outcome, never output, image or argument values.

// ErrToolArguments is wrapped by the error of a [ToolExecutor] whose arguments do not fit the tool.
var ErrToolArguments = errors.New("workruntime: the arguments do not fit the tool")

// ErrToolCommand is wrapped by the error of a [ToolExecutor] that refuses the command of the tool itself before anything starts:
// the word "workcore" names the program of this computer only as one of the commands of an agent (D-179 item 2, D-196, IMPL-117,
// D-223).
var ErrToolCommand = errors.New("workruntime: the computer refuses the command of the tool")

// ErrDesktopBusy reports that another trusted desktop operation holds the GUI lease.
var ErrDesktopBusy = errors.New("desktop_busy")

// toolCommandRefusal is what the agent is told about a command [ErrToolCommand] refused.
const toolCommandRefusal = "the computer refuses the command of this tool: a tool of a role runs the program of this computer only as \"workcore doc\", \"workcore video\" or an allowed operation of workcore meeting, project or demand (top, trend, regions)"

// ToolRun is the outcome of a run of a tool.
type ToolRun struct {
	// ExitCode is the exit status of the program, -1 when it was stopped.
	ExitCode int
	// Output is what the program wrote, bounded by the executor.
	Output string
	// Truncated reports output cut at the bound; TimedOut reports a run stopped at its time limit.
	Truncated, TimedOut bool
	// Leftover reports processes the program started that outlived it and were stopped with its process group; StopFailed
	// reports a group that could not be stopped, which is no success whatever the exit code (IMPL-072 A6.6).
	Leftover, StopFailed bool
	// StopUnproven reports that the computer could not hold the ended program, so what it left was not stopped after its end.
	StopUnproven bool
}

// ToolExecutor runs a tool of a role as one program with the values of the arguments as separate words, without a shell, in dir
// and within timeout. An error that wraps [ErrToolArguments] means the values do not fit; any other error means the program
// could not be started.
type ToolExecutor interface {
	Run(ctx context.Context, dir string, tool workrole.Tool, values map[string]string, timeout time.Duration) (ToolRun, error)
}

// ToolImageRun is the typed result of a versioned image tool. Its image bytes are transient and never part of a tool outcome or journal.
type ToolImageRun struct {
	// ExitCode is the status of the image tool process.
	ExitCode int
	// Truncated reports that its bounded image envelope was cut.
	Truncated bool
	// TimedOut reports that the process exceeded its execution limit.
	TimedOut bool
	// Leftover reports that the process started another process that outlived it.
	Leftover bool
	// StopFailed reports that the process group could not be stopped.
	StopFailed bool
	// StopUnproven reports that the process group could not be confirmed stopped.
	StopUnproven bool
	// Code is a bounded result classification, never tool output or image data.
	Code string
	// Message is a bounded explanation, never the image envelope or its bytes.
	Message string
	// ImageMIMEType is the validated MIME type of the image result.
	ImageMIMEType string
	// ImageData is the transient image result, separate from the durable tool outcome.
	ImageData []byte
}

// ImageToolExecutor runs a versioned image-output tool and returns its image separately from text output.
type ImageToolExecutor interface {
	RunImageOutput(ctx context.Context, dir string, tool workrole.Tool, values map[string]string, timeout time.Duration) (ToolImageRun, error)
}

// ToolRunTimeout is the time limit of one run of a tool; it is shorter than the time the CLI of the agent waits for a tool.
const ToolRunTimeout = workskillv1.ToolRunTimeout

// The outcomes the record of a call keeps. They are words of this program, never text of the tool.
const (
	toolOutcomeOK          = workstate.ToolSucceeded
	toolOutcomeFailed      = workstate.ToolExitFailed
	toolOutcomeTimedOut    = "timed_out"
	toolOutcomeStopUnknown = "stop_unproven"
	toolOutcomeNotStarted  = workstate.ToolNotStarted
	toolOutcomeRefused     = workstate.ToolNotPermitted
	toolOutcomeArguments   = workstate.ToolBadArguments
)

const nativeToolCallPrefix = "@host-tool:"

var toolCallNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// RoleToolCalls answers the work_tool calls of the participants of this computer's works.
type RoleToolCalls struct {
	store     workstate.Store
	tools     workstate.RoleToolStore
	consent   RoleCommandConsent
	folders   folderReader
	exec      ToolExecutor
	clock     ports.Clock
	home      string
	audience  ExchangeAudience
	workspace *Workspace
	github    GitHubReader
	services  ServiceReader
	images    ports.ImageGenerator
	// telegramMu orders the check and the record of the Telegram grants of this computer.
	telegramMu sync.Mutex
	// externals orders the external calls of each attempt.
	externals externalQueue
}

// NewRoleToolCalls wires the scenario to the store of the works (which must hold the skill sessions of the attempts), the
// store of the tools, the folders of the works, the executor and the clock. home is the directory a tool runs in for a work
// that has no folder: the home directory of the owner.
func NewRoleToolCalls(store workstate.Store, tools workstate.RoleToolStore, folders folderReader, exec ToolExecutor, clock ports.Clock, home string) *RoleToolCalls {
	return &RoleToolCalls{store: store, tools: tools, folders: folders, exec: exec, clock: clock, home: home}
}

// WithRoleCommandConsent provides Core's live decision for commands that require consent.
func (uc *RoleToolCalls) WithRoleCommandConsent(consent RoleCommandConsent) *RoleToolCalls {
	uc.consent = consent
	return uc
}

// WithWorkAudience sets the exchange audience of this computer's Works: the desktop selection and the Telegram writes are open only to a currently verified owner's private Work.
func (uc *RoleToolCalls) WithWorkAudience(audience ExchangeAudience) *RoleToolCalls {
	uc.audience = audience
	return uc
}

// WithProjectWorkspace gives project role tools the same attempt workspace resolver as the host worker.
func (uc *RoleToolCalls) WithProjectWorkspace(workspace *Workspace) *RoleToolCalls {
	uc.workspace = workspace
	return uc
}

func (uc *RoleToolCalls) ownerAudience(ctx context.Context, workID string, personalOnly bool) bool {
	if uc.audience == nil {
		return false
	}
	audiences, err := uc.audience.ExchangeAudience(ctx, workID)
	return err == nil && len(audiences) == 1 && audiences[0].WorkID == workID &&
		audiences[0].Version > 0 && audiences[0].Outcome == workbridgev1.ExchangeAudienceAllowed &&
		(!personalOnly || audiences[0].PersonalConversation)
}

// attemptRole is what the gate of a call finds in the state of the attempt: the role, and the work folder mode Core granted
// the participant for that role ("" when the work holds no grant for it).
type attemptRole struct {
	Role          string `json:"role"`
	Workspace     string `json:"workspace,omitempty"`
	CanShareView  bool   `json:"can_share_view,omitempty"`
	ItemID        string `json:"item_id,omitempty"`
	ParticipantID string `json:"participant_id,omitempty"`
}

// ToolPlace is what a run of a tool of a role is told about the places it may read and write (D-179 item 3); the executor
// gives it to the program in its environment.
type ToolPlace struct {
	// Folder is the work folder, empty when Mode is none.
	Folder string
	// Mode is the access of the role to Folder: none, read or write.
	Mode string
	// TurnDir is the area of the turn of the calling agent: the session folder the host sent with the call, after the work core
	// checked it (toolTurnArea); empty when the host sent none (an older host, a turn without a session) or it was not accepted.
	TurnDir string
	// Own says the copy belongs to one task of the work, so nobody else works in it now.
	Own bool
	// Attempt is who the tool runs for; the zero value is a run no attempt asked for.
	Attempt ToolAttempt
}

// ToolAttempt names the attempt a tool runs for, its task and its participant: the journal of the runs of a project keeps them.
type ToolAttempt struct{ ExecutionID, ItemID, ParticipantID string }

type toolPlaceKey struct{}

// WithToolPlace returns ctx carrying the place of the run of a tool.
func WithToolPlace(ctx context.Context, place ToolPlace) context.Context {
	return context.WithValue(ctx, toolPlaceKey{}, place)
}

// ToolPlaceFrom returns the place of the run of a tool ctx carries; ok is false when it carries none.
func ToolPlaceFrom(ctx context.Context) (place ToolPlace, ok bool) {
	place, ok = ctx.Value(toolPlaceKey{}).(ToolPlace)
	return place, ok
}

// toolPlace is the place of a run of a tool for a role whose granted mode is roleMode: the work folder with the lower of the
// mode of the folder and roleMode. A role with no known grant ("") reads the folder and never writes it.
func toolPlace(ctx context.Context, folders folderReader, workID, roleMode string) (ToolPlace, error) {
	none := ToolPlace{Mode: workbridgev1.WorkspaceNone}
	if folders == nil {
		return none, nil
	}
	path, mode, found, err := folders.Folder(ctx, workID)
	if err != nil {
		return ToolPlace{}, err
	}
	if !found || path == "" || workrole.WorkspaceRank(mode) < 1 {
		return none, nil
	}
	if roleMode == "" {
		roleMode = workbridgev1.WorkspaceRead
	}
	if workrole.WorkspaceRank(roleMode) < workrole.WorkspaceRank(mode) {
		mode = roleMode
	}
	if workrole.WorkspaceRank(mode) < 1 {
		return none, nil
	}
	return ToolPlace{Folder: path, Mode: mode}, nil
}

// grantedWorkspace is the work folder mode Core granted the participant of the attempt for its role, "" when none is known.
func grantedWorkspace(state work.State, attempt work.Attempt) string {
	return workstate.GrantedWorkspace(state, attempt)
}

// Call runs the tool named by the call for the attempt the host bound. The answers that are not a run are refusals with a code
// of [workskillv1] (tool_refused, tool_unknown, tool_arguments, tool_unavailable); a tool that ran is an applied
// answer whose Data is a [workskillv1.ToolOutcome], also when the program failed, and whose image is separate when declared. An
// error is returned only for a failure of this program's own store.
func (uc *RoleToolCalls) Call(ctx context.Context, binding workskillv1.Binding, call workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	skills, ok := uc.store.(workstate.SkillStore)
	if !ok || uc.tools == nil || uc.exec == nil {
		return workskillv1.ToolResponse{}, errors.New("workruntime: the tools of the roles are unavailable")
	}
	response := workskillv1.ToolResponse{Status: workskillv1.StatusRefused, Effect: workskillv1.EffectNone}
	if bad := checkToolCall(call); bad != "" {
		return refuseTool(response, workskillv1.CodeToolArguments, bad), nil
	}
	if call.Name == workskillv1.ReportProgressTool {
		return uc.reportProgress(ctx, skills, binding, call)
	}
	// The gate: the host binding is open and its attempt is the current one of the work. It runs in one short transaction with
	// the session of the attempt and leaves nothing but a private receipt; the program itself never runs inside it.
	gateID := nativeToolCallPrefix + newReceiptID()
	if gateID == nativeToolCallPrefix {
		return workskillv1.ToolResponse{}, errors.New("generate tool gate id")
	}
	gateFingerprint, err := skillFingerprint(binding, gateID, workskillv1.OperationTool, nil)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	_, state, raw, err := skills.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, gateID, gateFingerprint,
		func(state work.State, session workstate.SkillSession) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			gate := workskillv1.Response{RequestID: gateID, ReceiptID: newReceiptID(), Status: workskillv1.StatusApplied, Effect: workskillv1.EffectNone}
			if meta.Binding != binding || !meta.Native || meta.Closed {
				return skillReply(state, session, meta, responseRefusal(gate, "native_binding_mismatch", "the host binding is not open for this attempt", "", "", nil), nil, nil)
			}
			attempt, _, err := validateNativeAttempt(state, binding, false)
			if err != nil {
				return skillReply(state, session, meta, refusalResponse(gate, err, workskillv1.OperationTool, "", ""), nil, nil)
			}
			if !meta.matchesProject(state, attempt.ItemID) {
				return skillReply(state, session, meta, responseRefusal(gate, "project_attempt_unavailable", "the project workspace changed after the attempt opened", "", "", nil), nil, nil)
			}
			if state.ProjectNoticeAttempt(attempt.ExecutionRequestID) {
				return skillReply(state, session, meta, responseRefusal(gate, "project_notice_only", "read-only recovery notice", "", "", nil), nil, nil)
			}
			gate.Data = mustJSON(attemptRole{
				Role: attempt.Snapshot.Role, Workspace: grantedWorkspace(state, attempt),
				CanShareView:  call.Name == attachment.DesktopSelectionTool && desktopSelectionAttempt(state, attempt),
				ItemID:        attempt.ItemID,
				ParticipantID: attempt.ParticipantID,
			})
			return skillReply(state, session, meta, gate, nil, nil)
		})
	if errors.Is(err, workstate.ErrSkillCallLimit) {
		return refuseTool(response, "call_budget", "the current attempt exhausted its native call allowance"), nil
	}
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	var gate workskillv1.Response
	if err := json.Unmarshal(raw, &gate); err != nil {
		return workskillv1.ToolResponse{}, fmt.Errorf("decode tool gate: %w", err)
	}
	if gate.Status != workskillv1.StatusApplied {
		return refuseTool(response, gate.Code, gate.Message), nil
	}
	if state.Trial.Active() {
		switch call.Name {
		case workbridgev1.GitHubToolName, serviceToolName, workskillv1.GenerateImageTool, attachment.DesktopSelectionTool, projectDeliveryTool:
			return refuseTool(response, workskillv1.CodeToolRefused, work.TrialRefusal), nil
		}
	}
	if state.Project != nil && state.Project.Delivery != "" && call.Name == projectDeliveryTool {
		return refuseTool(response, workskillv1.CodeToolRefused, "the computer verifies project delivery through its signed observation source"), nil
	}
	var at attemptRole
	if err := json.Unmarshal(gate.Data, &at); err != nil {
		return workskillv1.ToolResponse{}, fmt.Errorf("decode tool gate: %w", err)
	}
	if at.Role == "" {
		// A service participant, and an item without a role, hold no role and so no tool.
		return refuseTool(response, workskillv1.CodeToolUnknown, "your role has no tool of this name"), nil
	}
	if call.Name == workbridgev1.GitHubToolName {
		return uc.githubRead(ctx, state, binding, at, call)
	}
	if call.Name == serviceToolName {
		return uc.serviceRead(ctx, state, binding, at, call, gateID)
	}
	if call.Name == workskillv1.GenerateImageTool {
		return uc.generateWorkImage(ctx, state, binding, at, call)
	}
	tools, err := uc.tools.RoleTools(ctx, binding.Ref.WorkID, at.Role)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	var stored *workstate.StoredTool
	for i := range tools {
		if tools[i].Tool.Name == call.Name {
			stored = &tools[i]
			break
		}
	}
	if stored == nil {
		return refuseTool(response, workskillv1.CodeToolUnknown, "your role has no tool of this name"), nil
	}
	now := uc.clock.Now().UnixMilli()
	record := func(outcome string) error {
		return uc.tools.RecordToolCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, at.Role, stored.Tool.Name, stored.Digest, outcome, now)
	}
	if stored.OwnerID == "" || stored.OwnerID != state.Work.OwnerID {
		return refuseTool(response, workskillv1.CodeToolUnavailable, "the tool is not held for the owner of this work on this computer"), nil
	}
	if len(stored.Tool.Variables) > 0 && !uc.privateDemand(ctx, state, *stored) {
		return refuseTool(response, workskillv1.CodeToolRefused, "Registry commands need the owner's personal chat."), record(toolOutcomeRefused)
	}
	external := externalTool(uc.exec, *stored)
	if external && state.ActionPending(at.ItemID, workstate.CommandAction(stored.Tool.Command)) {
		return refuseTool(response, workskillv1.CodeToolRefused, "The owner has not confirmed the outcome of the previous action. Do not repeat it."), record(toolOutcomeNotStarted)
	}
	if state.Trial.Active() && !trialCommand(uc.exec, *stored) {
		return refuseTool(response, workskillv1.CodeToolRefused, work.TrialRefusal), record(toolOutcomeRefused)
	}
	dir, place, err := uc.toolWorkspace(ctx, binding, state, at)
	if folderErr, ok := errors.AsType[*FolderError](err); ok && folderErr.Reason == projectTreeChanged && runsProject(uc.exec, stored.Tool) {
		// A run of this very participant that still goes may hold files in the copy; they are taken back at its end (D-223).
		if err := record(toolOutcomeNotStarted); err != nil {
			return workskillv1.ToolResponse{}, err
		}
		return refuseTool(response, workskillv1.CodeToolUnavailable, "the copy of the project holds files of a run that still goes; they are taken back when it ends: ask again in a minute"), nil
	}
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	if dir == "" {
		if err := record(toolOutcomeNotStarted); err != nil {
			return workskillv1.ToolResponse{}, err
		}
		return refuseTool(response, workskillv1.CodeToolUnavailable, "the tool has no directory to run in"), nil
	}
	if len(stored.Tool.Variables) > 0 && !place.AllowsDemand() {
		return refuseTool(response, workskillv1.CodeToolRefused, "This turn can read a folder. Ask for Wordstat separately in a personal chat without folder access."), record(toolOutcomeRefused)
	}
	if state.Trial.Active() && !trialFolder(state, dir) {
		return refuseTool(response, workskillv1.CodeToolRefused, work.TrialRefusal), record(toolOutcomeRefused)
	}
	place.TurnDir = toolTurnArea(ctx, uc.folders, binding.Ref.WorkID, uc.home, call.TurnDir)
	if place.TurnDir != "" && place.Folder != "" && overlapping(place.Folder, resolvedPath(place.TurnDir)) != overlapNone {
		place.TurnDir = ""
	}
	place.Attempt = ToolAttempt{ExecutionID: binding.Ref.ExecutionRequestID, ItemID: at.ItemID, ParticipantID: at.ParticipantID}
	runCtx := WithToolPlace(ctx, place)
	switch {
	case meetingv1.Operation(stored.Tool.Command) != "":
		runCtx = WithMeetingBasis(runCtx, MeetingBasis{Scope: meetingv1.WorkScope(state.Work.ID), OwnerLinks: OwnerMeetingLinks(state)})
	case runsProject(uc.exec, stored.Tool):
		runCtx = WithMeetingBasis(runCtx, MeetingBasis{Scope: meetingv1.WorkScope(state.Work.ID)})
	}
	permission, err := permit(ctx, uc.tools, uc.consent, state.Work.OwnerID, *stored)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	if permission != toolPermitted {
		outcome, code, message := permission.refusal("the owner refused this tool on the computer")
		return refuseTool(response, code, message), record(outcome)
	}
	var invocation string
	if external && stored.Tool.ImageOutputVersion == 0 && call.Name != attachment.DesktopSelectionTool {
		invocation, err = fingerprint("role_tool_invocation", struct {
			Tool      string
			Arguments map[string]string `json:",omitempty"`
		}{stored.Digest, call.Arguments})
		if err != nil {
			return workskillv1.ToolResponse{}, err
		}
	}
	if external {
		leave, err := uc.externals.enter(ctx, binding.Ref.ExecutionRequestID)
		if err != nil {
			return refuseTool(response, workskillv1.CodeToolUnavailable, "an earlier action of this turn still runs: ask again in a minute"), nil //nolint:nilerr // the call was given up while it waited, nothing was started
		}
		defer leave()
		waits, err := uc.telegramAwaited(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
		if err != nil {
			return workskillv1.ToolResponse{}, err
		}
		if waits {
			return refuseTool(response, workskillv1.CodeToolUnavailable, "an earlier Telegram write of this turn is still being confirmed: ask again in a minute"), record(toolOutcomeNotStarted)
		}
	}
	// The call is kept before anything starts: a program this computer lost sight of is known after a restart (D-245).
	started, err := uc.tools.BeginToolCall(ctx, workstate.ToolCall{
		WorkID: binding.Ref.WorkID, ExecutionRequestID: binding.Ref.ExecutionRequestID, RoleKey: at.Role, ToolName: stored.Tool.Name,
		Digest: stored.Digest, InvocationDigest: invocation, Outcome: workstate.ToolStarted, CalledAtMs: now, External: external,
	})
	if err != nil {
		return refuseTool(response, workskillv1.CodeToolUnavailable, "the computer could not keep the record of this call, so nothing was started"), nil //nolint:nilerr // the refusal is the answer: nothing ran
	}
	// The end is kept even when the caller has gone: the program has run.
	record = func(outcome string) error { return uc.tools.EndToolCall(context.WithoutCancel(ctx), started, outcome) }
	if call.Name == attachment.DesktopSelectionTool {
		return uc.shareDesktopSelection(runCtx, state, at, *stored, tools, dir, place.TurnDir, call.Arguments, record)
	}
	var run ToolRun
	var image *workskillv1.ToolImage
	imageFailed := false
	if stored.Tool.ImageOutputVersion != 0 {
		imageExec, ok := uc.exec.(ImageToolExecutor)
		if !ok {
			if err := record(toolOutcomeNotStarted); err != nil {
				return workskillv1.ToolResponse{}, err
			}
			return refuseTool(response, workskillv1.CodeToolUnavailable, "the image output tool is not supported by this computer"), nil
		}
		imageRun, imageErr := imageExec.RunImageOutput(runCtx, dir, stored.Tool, call.Arguments, ToolRunTimeout)
		err = imageErr
		run = ToolRun{
			ExitCode: imageRun.ExitCode, Truncated: imageRun.Truncated, TimedOut: imageRun.TimedOut,
			Leftover: imageRun.Leftover, StopFailed: imageRun.StopFailed, StopUnproven: imageRun.StopUnproven,
		}
		imageFailed = imageRun.Code != ""
		if imageFailed {
			// The image envelope and its bytes are intentionally absent from ToolOutcome.Output.
			run.Output = imageRun.Message
		}
		if !imageFailed && imageRun.ImageMIMEType != "" && len(imageRun.ImageData) > 0 {
			image = &workskillv1.ToolImage{MIMEType: imageRun.ImageMIMEType, Data: imageRun.ImageData}
		} else if !imageFailed {
			imageFailed = true
			run.Output = "The image tool did not return a usable image."
		}
	} else {
		run, err = uc.exec.Run(runCtx, dir, stored.Tool, call.Arguments, ToolRunTimeout)
	}
	switch {
	case errors.Is(err, ErrDesktopBusy):
		if rerr := record(toolOutcomeNotStarted); rerr != nil {
			return workskillv1.ToolResponse{}, rerr
		}
		return refuseTool(response, workskillv1.CodeToolUnavailable, ErrDesktopBusy.Error()), nil
	case errors.Is(err, ErrToolArguments):
		if rerr := record(toolOutcomeArguments); rerr != nil {
			return workskillv1.ToolResponse{}, rerr
		}
		return refuseTool(response, workskillv1.CodeToolArguments, err.Error()), nil
	case errors.Is(err, ErrToolCommand):
		if rerr := record(toolOutcomeNotStarted); rerr != nil {
			return workskillv1.ToolResponse{}, rerr
		}
		return refuseTool(response, workskillv1.CodeToolUnavailable, toolCommandRefusal), nil
	case err != nil:
		if rerr := record(toolOutcomeNotStarted); rerr != nil {
			return workskillv1.ToolResponse{}, rerr
		}
		return refuseTool(response, workskillv1.CodeToolUnavailable, "the tool could not be started"), nil
	}
	run.Output, run.Truncated = capToolOutput(run.Output, run.Truncated)
	outcome := toolOutcomeOK
	switch {
	case run.TimedOut:
		outcome = toolOutcomeTimedOut
	case invocation != "" && (run.StopFailed || run.StopUnproven):
		outcome = toolOutcomeStopUnknown
	case run.ExitCode != 0 || imageFailed || run.StopFailed || run.StopUnproven:
		outcome = toolOutcomeFailed
	}
	if err := record(outcome); err != nil {
		return workskillv1.ToolResponse{}, err
	}
	response.Status, response.Effect = workskillv1.StatusApplied, workskillv1.EffectNone
	if stored.Tool.ChangesState {
		response.Effect = workskillv1.EffectUnknown
	}
	response.Data = workskillv1.ToolOutcome{ExitCode: run.ExitCode, Output: run.Output, Truncated: run.Truncated, TimedOut: run.TimedOut}.Encode()
	response.Image = image
	return response, nil
}

func (uc *RoleToolCalls) toolWorkspace(ctx context.Context, binding workskillv1.Binding, st work.State, at attemptRole) (string, ToolPlace, error) {
	if key, _ := st.ProjectBox(at.ItemID); key != "" {
		box, err := uc.workspace.projectFolder(ctx, binding, at.Workspace, false)
		return box.RealPath, ToolPlace{Folder: box.RealPath, Mode: box.Mode, Own: true}, err
	}
	dir, err := toolDirectory(ctx, uc.folders, binding.Ref.WorkID, uc.home)
	if err != nil || dir == "" {
		return dir, ToolPlace{}, err
	}
	place, err := toolPlace(ctx, uc.folders, binding.Ref.WorkID, at.Workspace)
	return dir, place, err
}

// MaxToolOutputToAgent bounds the output of a tool the agent is given, so the answer, escaped for its transport, stays inside the
// bound of one answer of the native tools.
const MaxToolOutputToAgent = workbridgev1.MaxGitHubToolOutputBytes

// capToolOutput cuts the output at MaxToolOutputToAgent bytes on a rune boundary and reports whether it cut or the executor did.
func capToolOutput(out string, truncated bool) (string, bool) {
	if len(out) <= MaxToolOutputToAgent {
		return out, truncated
	}
	cut := MaxToolOutputToAgent
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut], true
}

func refuseTool(response workskillv1.ToolResponse, code, message string) workskillv1.ToolResponse {
	response.Status, response.Effect, response.Code, response.Message = workskillv1.StatusRefused, workskillv1.EffectNone, code, message
	return response
}

// checkToolCall checks the form of a call before anything is read: a tool name and arguments within their bounds, valid text.
func checkToolCall(call workskillv1.ToolCall) string {
	if !toolCallNamePattern.MatchString(call.Name) {
		return "name must be the name of a tool of your role"
	}
	if len(call.Arguments) > workskillv1.MaxToolCallArguments {
		return "too many arguments"
	}
	for name, value := range call.Arguments {
		if name == "" || len(name) > workskillv1.MaxToolArgumentName {
			return "an argument name is not valid"
		}
		if len(value) > workskillv1.MaxToolArgumentValueBytes || !utf8.ValidString(value) {
			return "the value of an argument is too long or is not text"
		}
	}
	return ""
}
