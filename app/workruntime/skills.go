package workruntime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	nativeReceiptCallPrefix = "@host-receipt:"
	nativeOpenCallPrefix    = "@host-open:"
	nativeCloseCallPrefix   = "@host-close:"
	nativeProjectCallPrefix = "@host-project:"
	maxOpenReceiptNotices   = 4
)

type skillMetadata struct {
	Native         bool
	Closed         bool
	RetryUnstarted bool
	Binding        workskillv1.Binding
	Catalog        string
	SkillNames     []string
	ReadBytes      int
	Messages       int
	Pending        *pendingSkillAction
	FinalResponse  *workskillv1.Response
	Project        *skillProjectWorkspace `json:",omitempty"`
}

type skillProjectWorkspace struct {
	Key       string
	Integrate bool
	Prepared  *projectWorkspaceVersion `json:",omitempty"`
}

type projectWorkspaceVersion struct {
	Box        string
	Mode       string
	Generation int64
	Commit     string   `json:",omitempty"`
	Digest     string   `json:",omitempty"`
	Base       string   `json:",omitempty"`
	Paths      []string `json:",omitempty"`
}

func (meta skillMetadata) matchesProject(st work.State, itemID string) bool {
	key, integrate := attemptProjectBox(st, meta.Binding.Ref.ExecutionRequestID, itemID)
	if meta.Project == nil {
		return key == ""
	}
	return key == meta.Project.Key && integrate == meta.Project.Integrate
}

// attemptProjectBox leaves a cooperator's frozen read request on the common Work folder.
func attemptProjectBox(st work.State, executionID, itemID string) (string, bool) {
	if snap, ok := st.AttemptSnapshot(executionID); ok && snap.ProjectRead {
		return "", false
	}
	return st.ProjectBox(itemID)
}

type pendingSkillAction struct {
	RequestID         string
	ReceiptID         string
	Binding           workskillv1.Binding
	Action            workbridgev1.Action
	TargetRevisions   map[string]int64
	AttemptItemID     string
	AttemptGeneration int64
	ConfigRevision    string
	SchemaKind        string
	Delivery          *work.ProjectDeliveryProof `json:",omitempty"`
}

// Skills implements the native attempt-bound participant callback. Reads are pure domain reads; every state-changing
// action is staged until RecordResult confirms the terminal execution report.
type Skills struct {
	store     workstate.Store
	clock     ports.Clock
	checks    *ResultChecks
	versions  AcceptanceVersions
	tools     workstate.RoleToolStore
	workspace *Workspace
	audience  ExchangeAudience
}

// acceptTree is the version of the tree of a work the work core fixed before a call (IMPL-072 A7.5).
type acceptTree struct {
	parts                   map[string]work.AcceptanceTree
	delivery                *work.ProjectDeliveryProof
	deliveryReviewBasis     *work.ProjectDeliveryBasis
	deliveryReviewWatermark string
	projectVersion          *work.ProjectVersionCheck
	digest                  string
	fixed                   bool
	commit                  string
	snapshot                bool
	snapshotFailure         string
	mergeCheck              *work.ProjectMergeCheck
}

// WithBatchVersions makes a staged action fix the version of the tree of its work first, so a staged acceptance of a part of a batch
// with checks is compared with the version the checks passed on as the completion will be (IMPL-072 A7.5). It returns uc.
func (uc *Skills) WithBatchVersions(v AcceptanceVersions) *Skills {
	uc.versions = v
	return uc
}

// WithResultChecks makes the hand-in of a result run the checks of the role first (D-134); without it no check runs.
func (uc *Skills) WithResultChecks(checks *ResultChecks) *Skills {
	uc.checks = checks
	return uc
}

// WithProjectWorkspace binds a verifier's hand-in to the Work box version it received at launch.
func (uc *Skills) WithProjectWorkspace(workspace *Workspace) *Skills {
	uc.workspace = workspace
	return uc
}

// resultChecks runs the checks of the role of the attempt for a call that hands in a result; nil for any other call, for a
// role without checks and for an attempt this computer does not hold (the call is then refused for its own reason).
func (uc *Skills) resultChecks(ctx context.Context, binding workskillv1.Binding, call workskillv1.Call) (*checkVerdict, error) {
	action, submit := submitForChecks(call)
	if !submit {
		return nil, nil
	}
	var st work.State
	var session workstate.SkillSession
	var err error
	if reader, ok := uc.store.(workstate.SkillSessionReader); ok && uc.checks != nil && uc.checks.workspace != nil {
		st, session, err = reader.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	} else {
		st, err = uc.store.Load(ctx, binding.Ref.WorkID)
	}
	if errors.Is(err, workstate.ErrUnknownWork) {
		return nil, nil
	}
	if err != nil {
		// A hand-in is never taken unchecked because the state could not be read: the agent repeats the call.
		return nil, fmt.Errorf("load work %q for the checks of the result: %w", binding.Ref.WorkID, err)
	}
	snapshot, ok := st.AttemptSnapshot(binding.Ref.ExecutionRequestID)
	if !ok || st.ProjectNoticeAttempt(binding.Ref.ExecutionRequestID) {
		return nil, nil
	}
	target := st.RequiredProjectDelivery(binding.Ref.ExecutionRequestID)
	if target != "" && len(action.Evidence) > 0 {
		switch action.Evidence[0] {
		case "verified":
			return uc.checks.runForDelivery(ctx, st, binding, snapshot.Role, target)
		case "blocked", "changes":
			return nil, nil
		}
	}
	if len(session.Data) != 0 {
		meta, err := decodeSkillMetadata(session.Data)
		if err != nil {
			return nil, err
		}
		for _, attempt := range st.Attempts {
			if attempt.ExecutionRequestID == binding.Ref.ExecutionRequestID && !meta.matchesProject(st, attempt.ItemID) {
				return nil, fmt.Errorf("%w: the project workspace changed after the attempt opened", work.ErrInvalidTransition)
			}
		}
	}
	return uc.checks.run(ctx, st, binding, snapshot.Role)
}

// NewSkills wires the native participant callback to the local work store.
func NewSkills(store workstate.Store) *Skills { return &Skills{store: store} }

// WithClock provides the host clock used by staged operations whose domain transition needs a time.
func (uc *Skills) WithClock(clock ports.Clock) *Skills {
	uc.clock = clock
	return uc
}

// WithRoleTools gives the scenario the tools of the roles of this computer's works: [Skills.Open] then tells the host whether the role of the
// attempt holds a tool that returns an image. Without it no attempt is said to.
func (uc *Skills) WithRoleTools(tools workstate.RoleToolStore) *Skills {
	uc.tools = tools
	return uc
}

// Open persists the native mode and trusted host binding before the CLI launches. A later binding can replace a closed
// one only when the local Work attempt is still current and the host generation advanced.
func (uc *Skills) Open(ctx context.Context, binding workskillv1.Binding, catalog string, skillNames []string) (workskillv1.OpenResult, error) {
	return uc.open(ctx, binding, catalog, skillNames, false)
}

// OpenProject opens an attempt for a host that can enforce attempt-specific project workspaces. Ordinary attempts
// keep the existing lifecycle; a project attempt cannot be opened through the legacy operation.
func (uc *Skills) OpenProject(ctx context.Context, binding workskillv1.Binding, catalog string, skillNames []string) (workskillv1.OpenResult, error) {
	return uc.open(ctx, binding, catalog, skillNames, true)
}

func (uc *Skills) open(ctx context.Context, binding workskillv1.Binding, catalog string, skillNames []string, projectWorkspace bool) (workskillv1.OpenResult, error) {
	store, ok := uc.store.(workstate.SkillStore)
	if !ok {
		return workskillv1.OpenResult{}, errors.New("workruntime: native participant calls need a skill-aware store")
	}
	// The catalog is the pinned version 1, or version 2 with the tool of the role (IMPL-070 B5a, D-129): the names must be exactly those of
	// the version the host names.
	if version, ok := workskillv1.IsCatalog(skillNames); !ok || version != catalog {
		return workskillv1.OpenResult{}, fmt.Errorf("%w: the native participant catalog is not the pinned version", work.ErrForbidden)
	}
	requestID := lifecycleRequestID(nativeOpenCallPrefix, binding)
	fingerprint, err := skillFingerprint(binding, requestID, "participant_open", mustJSON(struct {
		Catalog          string
		Names            []string
		ProjectWorkspace bool `json:",omitempty"`
	}{catalog, skillNames, projectWorkspace}))
	if err != nil {
		return workskillv1.OpenResult{}, err
	}
	var opened workskillv1.OpenResult
	receipt, current, raw, err := store.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, requestID, fingerprint,
		func(state work.State, session workstate.SkillSession) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			attempt, _, err := validateNativeAttempt(state, binding, false)
			if err != nil {
				return skillRefusal(state, session, requestID, err)
			}
			box, integrate := attemptProjectBox(state, attempt.ExecutionRequestID, attempt.ItemID)
			if box != "" && !projectWorkspace {
				return skillRefusal(state, session, requestID, fmt.Errorf("%w: this project attempt requires a host with project workspaces", work.ErrForbidden))
			}
			if meta.Native && meta.Binding != binding {
				if !meta.Closed || !meta.RetryUnstarted || binding.HostGeneration < meta.Binding.HostGeneration {
					err := fmt.Errorf("%w: a different native host binding is still current", work.ErrInvalidTransition)
					return skillRefusal(state, session, requestID, err)
				}
			}
			if meta.Native && meta.Binding == binding && meta.Closed {
				err := fmt.Errorf("%w: the native callback for this host attempt is already closed", work.ErrInvalidTransition)
				return skillRefusal(state, session, requestID, err)
			}
			meta.Native, meta.Closed, meta.Binding = true, false, binding
			meta.RetryUnstarted = false
			meta.Catalog, meta.SkillNames = catalog, slices.Clone(skillNames)
			meta.Project = nil
			if box != "" {
				meta.Project = &skillProjectWorkspace{Key: box, Integrate: integrate}
			}
			opened = workskillv1.OpenResult{
				CatalogVersion: catalog, SkillNames: slices.Clone(skillNames), SchemaKind: attempt.Snapshot.SchemaKind,
				RecentReceipts: recentReceiptNotices(state, session, binding.Ref.ExecutionRequestID), ProjectWorkspace: box != "",
				Lead: attempt.ParticipantID == state.Work.RepresentativeID, Engineer: state.Work.Engineer,
			}
			session.Data, err = encodeSkillMetadata(meta)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			response := workskillv1.Response{RequestID: requestID, ReceiptID: newReceiptID(), Status: workskillv1.StatusApplied, Effect: workskillv1.EffectNone}
			response.Data = mustJSON(opened)
			return state, nil, nil, session, mustJSON(response), nil
		})
	if err != nil {
		return workskillv1.OpenResult{}, err
	}
	if len(raw) == 0 {
		return workskillv1.OpenResult{}, errors.New("workruntime: native open receipt has no response")
	}
	var response workskillv1.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		return workskillv1.OpenResult{}, err
	}
	if response.Status == workskillv1.StatusRefused {
		return workskillv1.OpenResult{}, refusalFromResponse(response)
	}
	// Replaying a successful Open returns the original receipt without
	// invoking the callback. A durable stop after it still bars a launch.
	if receipt.Replayed && current.Project != nil {
		if _, _, err := validateNativeAttempt(current, binding, false); err != nil {
			return workskillv1.OpenResult{}, err
		}
	}
	if err := json.Unmarshal(response.Data, &opened); err != nil {
		return workskillv1.OpenResult{}, err
	}
	if current.Trial.Active() {
		opened.Trial = true
		opened.RoleImageOutput = false
		return opened, nil
	}
	images, err := uc.roleImageOutput(ctx, binding)
	if err != nil {
		return workskillv1.OpenResult{}, err
	}
	opened.RoleImageOutput = images
	return opened, nil
}

// roleImageOutput reports whether the role of the attempt holds a tool on this computer that can return a PNG to the model: it declares the PNG
// result, it is held for the owner of the work, and the owner has not refused its exact command (D-137), as the call of the tool requires. It is read
// after the binding is opened (and on a replay of the open alike), from the role the attempt was frozen with; an attempt without a role holds no tool.
func (uc *Skills) roleImageOutput(ctx context.Context, binding workskillv1.Binding) (bool, error) {
	if uc.tools == nil {
		return false, nil
	}
	st, err := uc.store.Load(ctx, binding.Ref.WorkID)
	if err != nil {
		return false, fmt.Errorf("load work %q for the tools of the attempt: %w", binding.Ref.WorkID, err)
	}
	snapshot, ok := st.AttemptSnapshot(binding.Ref.ExecutionRequestID)
	if !ok || snapshot.Role == "" {
		return false, nil
	}
	tools, err := uc.tools.RoleTools(ctx, binding.Ref.WorkID, snapshot.Role)
	if err != nil {
		return false, err
	}
	for _, t := range tools {
		if t.Tool.ImageOutputVersion != workrole.ToolImageOutputVersionPNGBase64V1 || t.OwnerID == "" || t.OwnerID != st.Work.OwnerID {
			continue
		}
		permission, err := permit(ctx, uc.tools, uc.checks.roleCommandConsent(), st.Work.OwnerID, t)
		if err != nil {
			return false, err
		}
		if permission == toolPermitted {
			return true, nil
		}
	}
	return false, nil
}

// Close revokes this binding's skill calls. It never proves that the CLI completed successfully and never applies a staged
// action; only a trusted terminal RecordResult does that.
func (uc *Skills) Close(ctx context.Context, binding workskillv1.Binding) error {
	return uc.closeBinding(ctx, binding, false)
}

// CloseUnstarted revokes a binding with the trusted host proof that its provider CLI was never launched. Only this
// disposition permits replacing the binding for the same current local attempt after a no-send retry.
func (uc *Skills) CloseUnstarted(ctx context.Context, binding workskillv1.Binding) error {
	return uc.closeBinding(ctx, binding, true)
}

func (uc *Skills) closeBinding(ctx context.Context, binding workskillv1.Binding, unstarted bool) error {
	store, ok := uc.store.(workstate.SkillStore)
	if !ok {
		return errors.New("workruntime: native participant calls need a skill-aware store")
	}
	requestID := lifecycleRequestID(nativeCloseCallPrefix, binding)
	if unstarted {
		requestID += ":not-started"
	}
	fingerprint, err := skillFingerprint(binding, requestID, "participant_close", json.RawMessage(`{}`))
	if err != nil {
		return err
	}
	_, _, raw, err := store.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, requestID, fingerprint,
		func(state work.State, session workstate.SkillSession) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			if !meta.Native || meta.Binding != binding {
				return skillRefusal(state, session, requestID, fmt.Errorf("%w: the native host binding is no longer current", work.ErrInvalidTransition))
			}
			if unstarted && meta.Closed && !meta.RetryUnstarted {
				return skillRefusal(state, session, requestID, fmt.Errorf("%w: a revoked or unknown-stop binding cannot be upgraded to not-started", work.ErrForbidden))
			}
			meta.Closed = true
			meta.RetryUnstarted = unstarted
			session.Data, err = encodeSkillMetadata(meta)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			response := workskillv1.Response{RequestID: requestID, ReceiptID: newReceiptID(), Status: workskillv1.StatusApplied, Effect: workskillv1.EffectNone}
			return state, nil, nil, session, mustJSON(response), nil
		})
	if err != nil {
		return err
	}
	var response workskillv1.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		return err
	}
	if response.Status == workskillv1.StatusRefused {
		return refusalFromResponse(response)
	}
	return nil
}

// Call executes one idempotent participant operation against the bound current attempt.
func (uc *Skills) Call(ctx context.Context, binding workskillv1.Binding, call workskillv1.Call) (workskillv1.Response, error) {
	store, ok := uc.store.(workstate.SkillStore)
	if !ok {
		return workskillv1.Response{}, errors.New("workruntime: native participant calls need a skill-aware store")
	}
	if call.RequestID == "" {
		return workskillv1.Response{}, fmt.Errorf("%w: a skill call needs request_id", work.ErrInvalid)
	}
	fingerprint, err := skillFingerprint(binding, call.RequestID, call.Operation, canonicalSkillArgs(call.Operation, call.Args))
	if err != nil {
		return workskillv1.Response{}, err
	}
	// The programs of the checks run here, outside the transaction of the call; what they found is applied inside it.
	checked, err := uc.resultChecks(ctx, binding, call)
	if err != nil {
		return workskillv1.Response{}, err
	}
	var tree acceptTree
	if call.Operation == workskillv1.OperationPrepare {
		tree = uc.preparationTree(ctx, binding, call)
	}
	var exactReceipts []workstate.SkillPriorCall
	if call.Operation == workskillv1.OperationReceipt {
		if decoded, bad := decodeSkillArgs(call.Operation, call.Args); bad == "" {
			in := decoded.(workskillv1.ReceiptArgs)
			reader, ok := uc.store.(workstate.SkillReceiptReader)
			if !ok {
				return workskillv1.Response{}, errors.New("exact receipt lookup is unavailable")
			}
			exactReceipts, err = reader.ReadSkillReceipts(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, in.OriginalRequestID, in.ReceiptID)
			if err != nil {
				return workskillv1.Response{}, err
			}
		}
	}
	var facts projectFacts
	if call.Operation == workskillv1.OperationPrepare {
		ctx = projectRead(ctx, uc.store, uc.audience, binding.Ref.WorkID, nowMs(uc.clock), &facts)
	}
	_, _, raw, err := store.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, call.RequestID, fingerprint,
		func(state work.State, session workstate.SkillSession) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			response := workskillv1.Response{RequestID: call.RequestID, ReceiptID: newReceiptID(), Status: workskillv1.StatusApplied, Effect: workskillv1.EffectNone}
			if response.ReceiptID == "" {
				return state, nil, nil, session, nil, errors.New("generate participant receipt id")
			}
			if meta.Binding != binding || !meta.Native || meta.Closed {
				return skillReply(state, session, meta, responseRefusal(response, "native_binding_mismatch", "the host binding is not open for this attempt", "", "", []string{"reopen the current host attempt"}), nil, nil)
			}
			attempt, actor, err := validateNativeAttempt(state, binding, call.Operation == workskillv1.OperationReceipt)
			if err != nil {
				return skillReply(state, session, meta, refusalResponse(response, err, call.Operation, "", ""), nil, nil)
			}
			if call.Operation != workskillv1.OperationReceipt && !meta.matchesProject(state, attempt.ItemID) {
				return skillReply(state, session, meta, responseRefusal(response, "project_attempt_unavailable", "the project workspace changed after the attempt opened", "", "", nil), nil, nil)
			}
			args, badArgs := decodeSkillArgs(call.Operation, call.Args)
			if badArgs != "" {
				return skillReply(state, session, meta, responseRefusal(response, "invalid_request", badArgs, "args", "", []string{"correct the named field and retry with a new request_id"}), nil, nil)
			}
			if argRequestID(args) != call.RequestID {
				return skillReply(state, session, meta, responseRefusal(response, "request_id_mismatch", "request_id must match the outer call id exactly", "request_id", "", []string{"use the same request_id in both places"}), nil, nil)
			}
			if call.Operation == workskillv1.OperationReceipt {
				session.PriorCalls = exactReceipts
			}
			return uc.applySkillOperation(state, session, meta, response, attempt, actor, call, args, checked, tree, facts)
		})
	if errors.Is(err, workstate.ErrFingerprintMismatch) {
		return responseRefusal(workskillv1.Response{RequestID: call.RequestID, ReceiptID: "conflict-" + fingerprint[:32]}, "request_id_conflict", "this request_id already belongs to a different operation or payload", "request_id", call.RequestID, []string{"read the original receipt using original_request_id", "use a new request_id for the corrected call"}), nil
	}
	if errors.Is(err, workstate.ErrSkillCallLimit) {
		return responseRefusal(workskillv1.Response{RequestID: call.RequestID, ReceiptID: "budget-" + fingerprint[:32]}, "call_budget", "the current attempt exhausted its native call allowance", "request_id", "", []string{"end this CLI turn; its completion and correction limits remain authoritative"}), nil
	}
	if err != nil {
		return workskillv1.Response{}, err
	}
	var response workskillv1.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		return workskillv1.Response{}, fmt.Errorf("decode participant skill receipt: %w", err)
	}
	if response.Status == workskillv1.StatusApplied && call.Operation == workskillv1.OperationRead {
		if args, bad := decodeSkillArgs(call.Operation, call.Args); bad == "" {
			read := args.(workskillv1.ReadArgs)
			if read.Operation == workskillv1.ReadProjectPathPeers {
				return uc.projectPathPeerResponse(ctx, binding, read.ItemID, response)
			}
		}
	}
	return response, nil
}

func (uc *Skills) preparationTree(ctx context.Context, binding workskillv1.Binding, call workskillv1.Call) acceptTree {
	args, bad := decodeSkillArgs(call.Operation, call.Args)
	if bad != "" {
		return acceptTree{}
	}
	act, err := parseSkillAction(string(args.(workskillv1.PrepareArgs).Action))
	if err != nil {
		return acceptTree{}
	}
	var tree acceptTree
	if act.Action == workbridgev1.ActionSubmit && uc.workspace != nil {
		tree = uc.workspace.projectReportTree(ctx, binding.Ref)
		tree.mergeCheck = uc.workspace.mergeCheck(ctx, binding.Ref)
	}
	tree.parts = acceptanceTrees(ctx, uc.versions, binding.Ref.WorkID, act)
	return tree
}

//nolint:gocritic // This helper preserves the atomic SkillTransition result tuple.
func (uc *Skills) applySkillOperation(state work.State, session workstate.SkillSession, meta skillMetadata, response workskillv1.Response, attempt work.Attempt, actor string, call workskillv1.Call, args any, checked *checkVerdict, tree acceptTree, facts projectFacts) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
	if meta.Pending != nil && call.Operation != workskillv1.OperationRead && call.Operation != workskillv1.OperationWorkList && call.Operation != workskillv1.OperationReceipt && call.Operation != workskillv1.OperationCancel {
		return skillReply(state, session, meta, responseRefusal(response, "pending_action", "a staged action is waiting for terminal completion", "action", meta.Pending.RequestID, []string{"read its receipt or cancel it before another write"}), nil, nil)
	}
	ref := skillCommandRef(call.RequestID, attempt.ExecutionRequestID)
	if state.ProjectNoticeAttempt(attempt.ExecutionRequestID) && (call.Operation == workskillv1.OperationSend || call.Operation == workskillv1.OperationCondition) {
		return skillReply(state, session, meta, responseRefusal(response, "project_notice_only", "read-only recovery notice", "", "", nil), nil, nil)
	}
	switch call.Operation {
	case workskillv1.OperationWorkList:
		in := args.(workskillv1.WorkListArgs)
		op := work.NativeListTasks
		if in.Kind == "participants" {
			op = work.NativeListParticipants
		} else if in.Kind != "tasks" && in.Kind != "items" {
			return skillReply(state, session, meta, responseRefusal(response, "invalid_request", "kind must be participants or tasks", "kind", "", []string{"use work_list with kind participants or tasks"}), nil, nil)
		}
		read := work.ReadNativeInput{ExecutionRequestID: attempt.ExecutionRequestID, Operation: op, Version: in.Version, Cursor: in.Cursor, MaxBytes: in.MaxBytes}
		page, err := state.ReadNative(read)
		return uc.nativeReadReply(state, session, meta, response, read, page, err)
	case workskillv1.OperationRead:
		in := args.(workskillv1.ReadArgs)
		if in.Operation == workskillv1.ReadProjectPathPeers {
			// A replay checks current access and fetches addresses again. The
			// receipt keeps only the outcome of validating the local call.
			return skillReply(state, session, meta, projectPathPeerRead(state, response, actor, in), nil, nil)
		}
		// Authorise the exact same scoped file. The host adds the local text after the receipt.
		if in.Operation == "transcribe_audio" {
			in.Operation = string(work.NativeReadAttachment)
		}
		read := work.ReadNativeInput{
			ExecutionRequestID: attempt.ExecutionRequestID, Operation: work.NativeReadOperation(in.Operation),
			ItemID: in.ItemID, SourceKind: work.NativeSourceKind(in.SourceKind), SourceID: in.SourceID,
			Version: in.Version, Cursor: in.Cursor, MaxBytes: in.MaxBytes,
		}
		page, err := state.ReadNative(read)
		return uc.nativeReadReply(state, session, meta, response, read, page, err)
	case workskillv1.OperationReceipt:
		in := args.(workskillv1.ReceiptArgs)
		matches := findSkillReceipts(session, state, actor, attempt.ExecutionRequestID, in.OriginalRequestID, in.ReceiptID)
		if len(matches) > 1 {
			response = responseRefusal(response, "receipt_ambiguous", "this original_request_id was used in multiple attempts; select an exact receipt_id", "original_request_id", in.OriginalRequestID, []string{"retry work_receipt with one receipt_id from candidates; do not repeat the original effect"})
			response.Data = mustJSON(struct {
				Candidates []skillReceiptMatch `json:"candidates"`
				More       bool                `json:"more"`
			}{matches[:min(len(matches), 16)], len(matches) > 16})
			return skillReply(state, session, meta, response, nil, nil)
		}
		var found *workstate.SkillCallReceipt
		if len(matches) == 1 {
			found = &matches[0].Receipt
		}
		if found == nil {
			return skillReply(state, session, meta, responseRefusal(response, "receipt_not_found", "no matching receipt is available to this participant", "original_request_id", in.OriginalRequestID, []string{"use the original request_id and receipt_id from the latest receipt notice"}), nil, nil)
		}
		response.Data = append(json.RawMessage(nil), found.Response...)
		return skillReply(state, session, meta, response, nil, nil)
	case workskillv1.OperationSend:
		in := args.(workskillv1.SendArgs)
		if in.Kind != workbridgev1.MessageNote && in.Kind != workbridgev1.MessageRequest && in.Kind != workbridgev1.MessageAnswer {
			return skillReply(state, session, meta, responseRefusal(response, "invalid_request", "kind must be note, request or answer", "kind", in.Kind, []string{"use work_condition to record a condition"}), nil, nil)
		}
		if meta.Messages >= workskillv1.MaxMessagesPerAttempt {
			return skillReply(state, session, meta, responseRefusal(response, "message_budget", "the attempt has used its message budget", "text", "", []string{"continue the work without another message"}), nil, nil)
		}
		a := workbridgev1.Action{Messages: []workbridgev1.Message{{To: in.To, Kind: in.Kind, Text: in.Text, ReplyTo: in.ReplyTo, QuestionID: in.QuestionID}}}
		next, evs, outs, err := sendTurnMessages(state, ref, attempt.ExecutionRequestID, a.Messages)
		if err != nil {
			return refusalSkillTransition(state, session, meta, response, err, call.Operation, "to", in.To)
		}
		meta.Messages++
		response.Effect = workskillv1.EffectCommitted
		response.Data = mustJSON(struct {
			MessageID string `json:"message_id"`
		}{workids.Derived("pm-", ref+"#0")})
		next, evs = settleNativeCompletion(state, next, evs, ref, nowMs(uc.clock), work.AcceptancePageCoverage{})
		return skillReply(state, session, meta, response, evs, outs, next)
	case workskillv1.OperationCondition:
		in := args.(workskillv1.ConditionArgs)
		if meta.Messages >= workskillv1.MaxMessagesPerAttempt {
			return skillReply(state, session, meta, responseRefusal(response, "message_budget", "the attempt has used its message budget", "interpretation", "", []string{"continue the work without another condition"}), nil, nil)
		}
		next, evs, outs, err := state.RecordCondition(work.RecordConditionInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: attempt.ExecutionRequestID,
			ConditionID: workids.Derived("cond-", ref), RootItemID: in.RootItemID, MessageID: in.MessageID, Interpretation: in.Interpretation,
		})
		if err != nil {
			return refusalSkillTransition(state, session, meta, response, err, call.Operation, "root_item_id", in.RootItemID)
		}
		meta.Messages++
		response.Effect = workskillv1.EffectCommitted
		response.Data = mustJSON(struct {
			ConditionID string `json:"condition_id"`
		}{workids.Derived("cond-", ref)})
		next, evs = settleNativeCompletion(state, next, evs, ref, nowMs(uc.clock), work.AcceptancePageCoverage{})
		return skillReply(state, session, meta, response, evs, outs, next)
	case workskillv1.OperationPrepare:
		in := args.(workskillv1.PrepareArgs)
		if len(in.ExpectedRevisions) > work.MaxDelegatedParts+1 {
			return skillReply(state, session, meta, responseRefusal(response, "invalid_request", "too many expected task revisions", "expected_revisions", "", []string{workskillv1.OperationWorkList}), nil, nil)
		}
		if meta.Pending != nil {
			return skillReply(state, session, meta, responseRefusal(response, "pending_action", "another action is already staged", "action", meta.Pending.RequestID, []string{"cancel the staged action before replacing it"}), nil, nil)
		}
		act, err := parseSkillAction(string(in.Action))
		if err != nil {
			return skillReply(state, session, meta, responseRefusal(response, "invalid_action", err.Error(), "action", "", []string{"correct the action and retry with a new request_id"}), nil, nil)
		}
		snapshot, ok := state.AttemptSnapshot(attempt.ExecutionRequestID)
		if !ok {
			return skillReply(state, session, meta, refusalResponse(response, work.ErrInvalidTransition, call.Operation, "action", ""), nil, nil)
		}
		if err := allowedByNativeSchema(snapshot.SchemaKind, actor == state.Work.RepresentativeID, act); err != nil {
			return skillReply(state, session, meta, responseRefusal(response, "invalid_action", err.Error(), "action", "", []string{"use only an action supported by this attempt"}), nil, nil)
		}
		if act.Action == workbridgev1.ActionDelegate && act.Understanding == nil && state.UnderstandingDue(attempt.ExecutionRequestID) {
			refusal := responseRefusal(response, "understanding_required", "Before first handing off this task, tell the owner what you understood with summary, doneWhen and decided (if any).", "understanding", attempt.ItemID,
				[]string{"Add understanding and call work_prepare with a new request_id."})
			return skillReply(state, session, meta, refusal, nil, nil)
		}
		if act.Action == workbridgev1.ActionSubmit && act.Audience == "" && state.AudienceDue(attempt.ExecutionRequestID) {
			refusal := responseRefusal(response, "audience_required", "Choose audience=owner if the owner should read this result, or audience=team to keep it inside the Work.", "audience", attempt.ItemID,
				[]string{"Set audience and call work_prepare with a new request_id."})
			return skillReply(state, session, meta, refusal, nil, nil)
		}
		if projectResultSubmit(act) && !meta.provesProjectTree(tree) {
			return skillReply(state, session, meta, projectTreeRefusal(response), nil, nil)
		}
		coverage := skillAcceptanceCoverage(session, state, actor, attempt.ExecutionRequestID)
		coverage.TreeFixed, coverage.TreeDigest, coverage.Trees = tree.fixed, tree.digest, tree.parts
		coverage.ProjectVersion, coverage.MergeCheck = tree.projectVersion, tree.mergeCheck
		if state.ProjectDeliveryReview(attempt.ExecutionRequestID) {
			// This call only validates the proposed action. The terminal report
			// confirms the current monitor before applying any effects.
			if basis, ok := state.ProjectDeliveryBasis(); ok {
				coverage.DeliveryReviewBasis = &basis
			}
		}
		act.Evidence = agentEvidence(act.Evidence)
		if checked != nil && act.Action == workbridgev1.ActionSubmit {
			if checked.Refuse {
				return skillReply(state, session, meta, responseRefusal(response, CodeChecksFailed, checked.Message, "action", "", []string{"fix what the check reports", workskillv1.OperationPrepare}), nil, nil)
			}
			if state.Project != nil && len(act.Evidence) > 0 && act.Evidence[0] == "verified" {
				// The protocol marker and each numbered observation have priority over auxiliary checks.
				act.Evidence = mergeEvidence(act.Evidence, checked.Evidence)
			} else {
				act.Evidence = withCheckEvidence(act.Evidence, checked.Evidence)
			}
			if checked.Delivery != nil && tree.fixed && checked.Delivery.Version == tree.commit {
				coverage.Delivery = checked.Delivery
			}
		}
		if _, _, _, err := applyProjectAction(state, ref, attempt.ExecutionRequestID, act, nowMs(uc.clock), coverage, facts); err != nil {
			return refusalSkillTransition(state, session, meta, response, err, call.Operation, actionField(act), actionTarget(act))
		}
		targets := actionTargetRevisions(state, attempt, act)
		for id, revision := range in.ExpectedRevisions {
			if expected, ok := targets[id]; !ok || expected != revision {
				return skillReply(state, session, meta, responseRefusal(response, "stale_revision", "the expected task revision does not match the current task", "expected_revisions", id, []string{workskillv1.OperationWorkList, "prepare with the exact current task revision"}), nil, nil)
			}
		}
		if act.Action == workbridgev1.ActionAssign {
			for _, assignment := range act.Assignments {
				if _, ok := in.ExpectedRevisions[assignment.ItemID]; !ok {
					return skillReply(state, session, meta, responseRefusal(response, "revision_required", "assign requires the task revision read from work_list", "expected_revisions", assignment.ItemID, []string{workskillv1.OperationWorkList, "include each assignment task revision"}), nil, nil)
				}
			}
		}
		meta.Pending = &pendingSkillAction{
			RequestID: call.RequestID, ReceiptID: response.ReceiptID, Binding: meta.Binding, Action: act,
			TargetRevisions: targets, AttemptItemID: attempt.ItemID, AttemptGeneration: attempt.Generation,
			ConfigRevision: snapshot.ConfigRevision, SchemaKind: snapshot.SchemaKind,
			Delivery: coverage.Delivery,
		}
		response.Status, response.Effect = workskillv1.StatusPending, workskillv1.EffectNone
		response.Data = mustJSON(struct {
			State     string `json:"state"`
			RequestID string `json:"request_id"`
			ReceiptID string `json:"receipt_id"`
		}{"staged", call.RequestID, response.ReceiptID})
		return skillReply(state, session, meta, response, nil, nil)
	case workskillv1.OperationCancel:
		if meta.Pending == nil {
			response.Data = mustJSON(struct {
				State string `json:"state"`
			}{"nothing_pending"})
			return skillReply(state, session, meta, response, nil, nil)
		}
		cancelled := meta.Pending.RequestID
		updatePrepareReceipt(&session, cancelled, workskillv1.Response{RequestID: cancelled, ReceiptID: meta.Pending.ReceiptID, Status: workskillv1.StatusRefused, Effect: workskillv1.EffectNone, Code: "prepared_cancelled", Message: "the pending action was cancelled before application"})
		meta.Pending = nil
		response.Data = mustJSON(struct {
			State            string `json:"state"`
			CancelledRequest string `json:"cancelled_request_id"`
		}{"cancelled", cancelled})
		return skillReply(state, session, meta, response, nil, nil)
	}
	return skillReply(state, session, meta, responseRefusal(response, "unknown_op", "the participant operation is not supported", "operation", call.Operation, []string{"use an installed work skill"}), nil, nil)
}

//nolint:gocritic // This helper preserves the atomic SkillTransition result tuple.
func (uc *Skills) nativeReadReply(state work.State, session workstate.SkillSession, meta skillMetadata, response workskillv1.Response, in work.ReadNativeInput, page work.NativeReadPage, err error) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
	if err != nil {
		return skillReply(state, session, meta, nativeReadRefusal(response, in, err), nil, nil)
	}
	raw := mustJSON(page)
	// Leave room for the private protocol envelope and the MCP text-content escaping. Canonical acceptance pages are
	// at most 24 KiB of source and fit even under worst-case JSON escaping; an oversized ordinary source can use smaller
	// pages. Reject before storing any read coverage or claiming that its content was delivered.
	if len(raw) > 192<<10 {
		return skillReply(state, session, meta, responseRefusal(response, "read_page_too_large", "the encoded source page exceeds the native response bound", "max_bytes", "", []string{"retry the read with a smaller max_bytes and a new request_id; no page coverage was recorded"}), nil, nil)
	}
	if meta.ReadBytes+len(raw) > workskillv1.MaxReadBytesPerAttempt {
		return skillReply(state, session, meta, responseRefusal(response, "read_budget", "the attempt has used its primary-read byte budget", "max_bytes", "", []string{"continue with the sources already read"}), nil, nil)
	}
	meta.ReadBytes += len(raw)
	for _, ref := range page.AcceptancePages {
		coverage := workstate.SkillCoverage{
			ExecutionRequestID: page.ExecutionRequestID, ParticipantID: page.ParticipantID, ItemID: ref.ItemID,
			PacketVersion: ref.PacketVersion, PageNumber: ref.PageNumber,
		}
		if !slices.Contains(session.Coverage, coverage) {
			session.Coverage = append(session.Coverage, coverage)
		}
	}
	response.Data = raw
	return skillReply(state, session, meta, response, nil, nil)
}

//nolint:gocritic // This helper preserves the atomic SkillTransition result tuple.
func skillReply(state work.State, session workstate.SkillSession, meta skillMetadata, response workskillv1.Response, events []work.Event, outgoing []work.Outgoing, nexts ...work.State) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
	if len(nexts) > 0 {
		state = nexts[0]
	}
	var err error
	session.Data, err = encodeSkillMetadata(meta)
	if err != nil {
		return state, nil, nil, session, nil, err
	}
	return state, events, outgoing, session, mustJSON(response), nil
}

//nolint:gocritic // This helper preserves the atomic SkillTransition result tuple.
func skillRefusal(state work.State, session workstate.SkillSession, requestID string, err error) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
	response := workskillv1.Response{RequestID: requestID, ReceiptID: newReceiptID(), Status: workskillv1.StatusRefused, Effect: workskillv1.EffectNone}
	response = refusalResponse(response, err, "", "", "")
	return state, nil, nil, session, mustJSON(response), nil
}

//nolint:gocritic // This helper preserves the atomic SkillTransition result tuple.
func refusalSkillTransition(state work.State, session workstate.SkillSession, meta skillMetadata, response workskillv1.Response, err error, op, field, target string) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
	return skillReply(state, session, meta, refusalResponse(response, err, op, field, target), nil, nil)
}

func refusalResponse(response workskillv1.Response, err error, op, field, target string) workskillv1.Response {
	response.Status, response.Effect = workskillv1.StatusRefused, workskillv1.EffectNone
	response.Code, response.Message, response.Field, response.TargetID = work.RefusalCode(err), err.Error(), field, target
	if response.Code == "" {
		response.Code, _ = workstate.RefusalCode(err)
	}
	if response.Code == "" {
		response.Code = "invalid_request"
	}
	switch response.Code {
	case work.CodeOwnerMessageRouted, work.CodeAlreadyTold:
		response.Field = "audience"
	case work.CodeProjectConditionsUnsorted:
		response.Field = "understanding"
		response.Recovery = []string{"Classify every pc-id listed in the error in fromProject or notHere and call work_prepare with a new request_id."}
		return response
	case work.CodeConditionNeedsOwnerWords:
		response.Field = "understanding.keep"
		response.Recovery = []string{"Omit keep unless the owner expressed a project preference after a previous result. Call work_prepare with a new request_id."}
		return response
	case work.CodeDecisionRequired:
		response.Field = "decision"
	case work.CodeReturnWithoutGround:
		response.Field = "criterion"
	}
	response.Recovery = recoveryFor(op, response.Code)
	return response
}

func responseRefusal(response workskillv1.Response, code, message, field, target string, recovery []string) workskillv1.Response {
	response.Status, response.Effect = workskillv1.StatusRefused, workskillv1.EffectNone
	response.Code, response.Message, response.Field, response.TargetID = code, message, field, target
	response.Recovery = slices.Clone(recovery)
	return response
}

func recoveryFor(_, code string) []string {
	switch code {
	case work.CodeDevelopmentPacket:
		return []string{"read the Development stage in the current assignment", "on the parent board use delegate with the required after and afterItems and include the shown parts in accept when the Work offers it", workskillv1.OperationPrepare}
	case work.CodeDecisionRequired:
		return []string{"fill decision with breaks, verify, simpler and undo, one line each in the owner's language", workskillv1.OperationPrepare}
	case work.CodeReturnRoundsUsed:
		return []string{"accept the shown result with the gap named, stop the part with a replacement, or ask the owner through the representative", workskillv1.OperationPrepare}
	case work.CodeReturnWithoutGround:
		return []string{"name the number of the broken Done when condition in criterion, or quote the owner's exact words with their message id in ownerQuote", workskillv1.OperationRead, workskillv1.OperationPrepare}
	case work.CodeReturnSpent:
		return []string{"ask the owner whether to fix it again, accept it as it is, or stop", workskillv1.OperationPrepare}
	case work.CodeReturnProjectBoard:
		return []string{"change the course of the project with replan", workskillv1.OperationPrepare}
	case work.CodeQuestionOpen:
		return []string{"prepare answer with the owner's words, relay_question or dismiss_question for the named question, then submit in your next turn", workskillv1.OperationPrepare}
	case work.CodePartNotYours:
		return []string{"choose a part you posted yourself", workskillv1.OperationWorkList}
	case work.CodeResultNotShown, work.NativeReadStaleCode:
		return []string{workskillv1.OperationRead, "retry with the current source version", workskillv1.OperationPrepare}
	case work.CodeOwnerMessageRouted, work.CodeAlreadyTold:
		return []string{"Set audience=team and call work_prepare with a new request_id."}
	case "not_found", "invalid_transition", "stale_revision":
		return []string{workskillv1.OperationWorkList, workskillv1.OperationRead}
	case "pending_action":
		return []string{workskillv1.OperationReceipt, workskillv1.OperationCancel}
	default:
		return []string{"correct the named field", workskillv1.OperationWorkList, workskillv1.OperationRead}
	}
}

func refusalFromResponse(response workskillv1.Response) error {
	if err := workstate.RefusalError(response.Code); err != nil {
		return err
	}
	return fmt.Errorf("workruntime: %s: %s", response.Code, response.Message)
}

func canonicalSkillArgs(operation string, raw json.RawMessage) json.RawMessage {
	args, bad := decodeSkillArgs(operation, raw)
	if bad == "" {
		if prepared, ok := args.(workskillv1.PrepareArgs); ok {
			if action, err := parseSkillAction(string(prepared.Action)); err == nil {
				prepared.Action = mustJSON(action)
				args = prepared
			}
		}
		return mustJSON(args)
	}
	var generic any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&generic) == nil {
		if encoded, err := json.Marshal(generic); err == nil {
			return encoded
		}
	}
	return raw
}

func decodeSkillArgs(operation string, raw []byte) (decoded any, reason string) {
	var args any
	switch operation {
	case workskillv1.OperationWorkList:
		args = &workskillv1.WorkListArgs{}
	case workskillv1.OperationRead:
		args = &workskillv1.ReadArgs{}
	case workskillv1.OperationReceipt:
		args = &workskillv1.ReceiptArgs{}
	case workskillv1.OperationSend:
		args = &workskillv1.SendArgs{}
	case workskillv1.OperationCondition:
		args = &workskillv1.ConditionArgs{}
	case workskillv1.OperationPrepare:
		args = &workskillv1.PrepareArgs{}
	case workskillv1.OperationCancel:
		args = &workskillv1.CancelArgs{}
	default:
		return nil, "operation is not supported"
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || len(raw) > workskillv1.MaxCallArgsBytes {
		return nil, "args must be one bounded JSON object"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(args); err != nil {
		return nil, "args do not match the operation schema: " + err.Error()
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, "args contain data after the operation object"
	}
	return dereferenceArgs(args), ""
}

func dereferenceArgs(args any) any {
	switch in := args.(type) {
	case *workskillv1.WorkListArgs:
		return *in
	case *workskillv1.ReadArgs:
		return *in
	case *workskillv1.ReceiptArgs:
		return *in
	case *workskillv1.SendArgs:
		return *in
	case *workskillv1.ConditionArgs:
		return *in
	case *workskillv1.PrepareArgs:
		return *in
	case *workskillv1.CancelArgs:
		return *in
	default:
		return nil
	}
}

func argRequestID(args any) string {
	switch in := args.(type) {
	case workskillv1.WorkListArgs:
		return in.RequestID
	case workskillv1.ReadArgs:
		return in.RequestID
	case workskillv1.ReceiptArgs:
		return in.RequestID
	case workskillv1.SendArgs:
		return in.RequestID
	case workskillv1.ConditionArgs:
		return in.RequestID
	case workskillv1.PrepareArgs:
		return in.RequestID
	case workskillv1.CancelArgs:
		return in.RequestID
	default:
		return ""
	}
}

func decodeSkillMetadata(raw []byte) (skillMetadata, error) {
	if len(raw) == 0 {
		return skillMetadata{}, nil
	}
	var meta skillMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return skillMetadata{}, fmt.Errorf("decode native skill metadata: %w", err)
	}
	return meta, nil
}

func encodeSkillMetadata(meta skillMetadata) (json.RawMessage, error) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("encode native skill metadata: %w", err)
	}
	return raw, nil
}

func validateNativeAttempt(state work.State, binding workskillv1.Binding, allowCompleted bool) (work.Attempt, string, error) {
	if binding.HostAttemptID == "" || binding.HostFence == "" || binding.HostGeneration < 1 {
		return work.Attempt{}, "", fmt.Errorf("%w: incomplete trusted host binding", work.ErrForbidden)
	}
	if state.Work.ID == "" || state.Work.ID != binding.Ref.WorkID {
		return work.Attempt{}, "", fmt.Errorf("%w: the Work binding names another work", work.ErrForbidden)
	}
	for _, attempt := range state.Attempts {
		if attempt.ExecutionRequestID != binding.Ref.ExecutionRequestID {
			continue
		}
		if !allowCompleted && (attempt.Outcome != work.OutcomeOpen || state.ExecutionStopped(attempt.ItemID) || state.ResultDisposition(attempt.ExecutionRequestID) != threadcore.DispositionJudge) {
			return work.Attempt{}, "", fmt.Errorf("%w: the Work attempt is no longer current", work.ErrInvalidTransition)
		}
		if attempt.Snapshot.ConfigRevision == "" || attempt.Snapshot.ConfigRevision != state.Work.ConfigRevision {
			return work.Attempt{}, "", fmt.Errorf("%w: the Work configuration changed after the attempt was scheduled", work.ErrInvalidTransition)
		}
		if !attempt.Snapshot.Schema {
			return work.Attempt{}, "", fmt.Errorf("%w: this Work attempt was not admitted for native participant skills", work.ErrForbidden)
		}
		return attempt, attempt.ParticipantID, nil
	}
	return work.Attempt{}, "", fmt.Errorf("%w: Work attempt %q was not found", work.ErrNotFound, binding.Ref.ExecutionRequestID)
}

func skillAcceptanceCoverage(session workstate.SkillSession, state work.State, actor, currentExecution string) work.AcceptancePageCoverage {
	coverage := work.AcceptancePageCoverage{ParticipantID: actor}
	currentValid := false
	eligible := map[string]string{}
	for _, attempt := range state.Attempts {
		if attempt.ParticipantID != actor {
			continue
		}
		if attempt.ExecutionRequestID == currentExecution {
			currentValid = attempt.Outcome == work.OutcomeOpen && state.ResultDisposition(currentExecution) == threadcore.DispositionJudge
			continue
		}
		if coverageEligible(string(attempt.Outcome)) {
			eligible[attempt.ExecutionRequestID] = string(attempt.Outcome)
		}
	}
	if !currentValid {
		return coverage
	}
	for _, page := range session.Coverage {
		if page.ExecutionRequestID == currentExecution && page.ParticipantID == actor && (page.Outcome == "" || page.Outcome == string(work.OutcomeOpen)) {
			coverage.Current = append(coverage.Current, work.AcceptancePageRef{ItemID: page.ItemID, PacketVersion: page.PacketVersion, PageNumber: page.PageNumber})
		}
	}
	for _, page := range session.PriorCoverage {
		if page.ParticipantID != actor || eligible[page.ExecutionRequestID] == "" || eligible[page.ExecutionRequestID] != page.Outcome {
			continue
		}
		ref := work.AcceptancePageRef{ItemID: page.ItemID, PacketVersion: page.PacketVersion, PageNumber: page.PageNumber}
		if !slices.Contains(coverage.Prior, ref) {
			coverage.Prior = append(coverage.Prior, ref)
		}
	}
	return coverage
}

func coverageEligible(outcome string) bool {
	switch work.AttemptOutcome(outcome) {
	case work.OutcomeSubmitted, work.OutcomeSuspended, work.OutcomeContinued:
		return true
	default:
		return false
	}
}

func actionTargetRevisions(state work.State, attempt work.Attempt, action workbridgev1.Action) map[string]int64 {
	ids := append([]string{attempt.ItemID}, action.Accept...)
	switch action.Action {
	case workbridgev1.ActionAcceptPart, workbridgev1.ActionStopPart, workbridgev1.ActionReturnPart,
		workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionRetask:
		if action.ItemID != "" {
			ids = append(ids, action.ItemID)
		}
	case workbridgev1.ActionAssign:
		for _, assignment := range action.Assignments {
			ids = append(ids, assignment.ItemID)
		}
	}
	revisions := make(map[string]int64, len(ids))
	for _, id := range ids {
		if item, ok := state.Item(id); ok {
			revisions[id] = item.Revision
		}
	}
	return revisions
}

func actionField(action workbridgev1.Action) string {
	if len(action.Accept) > 0 && action.ItemID == "" {
		return "accept"
	}
	switch action.Action {
	case workbridgev1.ActionAcceptPart, workbridgev1.ActionStopPart, workbridgev1.ActionReturnPart,
		workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionRetask:
		return "item_id"
	case workbridgev1.ActionAssign:
		return "assignments"
	case workbridgev1.ActionDelegate:
		return "parts"
	case workbridgev1.ActionAnswer:
		return "question_id"
	case workbridgev1.ActionAcceptRequest:
		return "request_message_id"
	default:
		return "action"
	}
}

func actionTarget(action workbridgev1.Action) string {
	if action.ItemID != "" {
		return action.ItemID
	}
	if len(action.Assignments) > 0 {
		return action.Assignments[0].ItemID
	}
	if len(action.Accept) == 1 {
		return action.Accept[0]
	}
	return ""
}

type skillReceiptMatch struct {
	ReceiptID          string                     `json:"receipt_id"`
	ExecutionRequestID string                     `json:"execution_request_id"`
	ItemID             string                     `json:"item_id"`
	RootItemID         string                     `json:"root_item_id"`
	Status             workskillv1.CallStatus     `json:"status"`
	Effect             workskillv1.Effect         `json:"effect"`
	Receipt            workstate.SkillCallReceipt `json:"-"`
}

func findSkillReceipts(session workstate.SkillSession, state work.State, actor, currentExecution, requestID, receiptID string) []skillReceiptMatch {
	var matches []skillReceiptMatch
	seen := map[string]bool{}
	add := func(execution string, call workstate.SkillCallReceipt) {
		if call.RequestID != requestID || privateSkillRequest(call.RequestID) {
			return
		}
		var response workskillv1.Response
		if json.Unmarshal(call.Response, &response) != nil || response.ReceiptID == "" || seen[response.ReceiptID] || receiptID != "" && response.ReceiptID != receiptID {
			return
		}
		for _, attempt := range state.Attempts {
			if attempt.ExecutionRequestID != execution || attempt.ParticipantID != actor || execution != currentExecution && !priorCompleted(string(attempt.Outcome)) {
				continue
			}
			root := attempt.ItemID
			for range len(state.Items) {
				item, ok := state.Item(root)
				if !ok {
					break
				}
				parent := item.ParentID
				if parent == "" {
					parent = item.ReviewOf
				}
				if parent == "" {
					parent = item.FixOf
				}
				if parent == "" {
					break
				}
				root = parent
			}
			seen[response.ReceiptID] = true
			matches = append(matches, skillReceiptMatch{ReceiptID: response.ReceiptID, ExecutionRequestID: execution, ItemID: attempt.ItemID, RootItemID: root, Status: response.Status, Effect: response.Effect, Receipt: call})
			break
		}
	}
	for _, call := range session.Calls {
		add(currentExecution, call)
	}
	for _, call := range session.PriorCalls {
		add(call.ExecutionRequestID, call.Receipt)
	}
	return matches
}

func priorCompleted(outcome string) bool { return outcome != string(work.OutcomeOpen) }

func recentReceiptNotices(state work.State, session workstate.SkillSession, currentExecution string) []workskillv1.ReceiptNotice {
	var receipts []workstate.SkillCallReceipt
	actor := ""
	for _, attempt := range state.Attempts {
		if attempt.ExecutionRequestID == currentExecution {
			actor = attempt.ParticipantID
			break
		}
	}
	for _, call := range session.Calls {
		if !privateSkillRequest(call.RequestID) {
			receipts = append(receipts, call)
		}
	}
	for _, call := range session.PriorCalls {
		if call.ParticipantID == actor && priorCompleted(call.Outcome) && !privateSkillRequest(call.Receipt.RequestID) {
			receipts = append(receipts, call.Receipt)
		}
	}
	var notices []workskillv1.ReceiptNotice
	seen := map[string]bool{}
	for _, call := range receipts {
		var response workskillv1.Response
		if json.Unmarshal(call.Response, &response) != nil || (response.Status != workskillv1.StatusRefused && response.Status != workskillv1.StatusPending && response.Effect != workskillv1.EffectCommitted) {
			continue
		}
		if seen[response.ReceiptID] {
			continue
		}
		seen[response.ReceiptID] = true
		notices = append(notices, workskillv1.ReceiptNotice{
			RequestID: response.RequestID, ReceiptID: response.ReceiptID, Status: response.Status, Effect: response.Effect,
			Code: response.Code, Message: response.Message, Field: response.Field, TargetID: response.TargetID, Recovery: slices.Clone(response.Recovery),
		})
	}
	if len(notices) > maxOpenReceiptNotices {
		notices = append([]workskillv1.ReceiptNotice(nil), notices[len(notices)-maxOpenReceiptNotices:]...)
	}
	return notices
}

func lifecycleRequestID(prefix string, binding workskillv1.Binding) string {
	raw, _ := json.Marshal(binding)
	digest := sha256.Sum256(raw)
	return prefix + hex.EncodeToString(digest[:12])
}

func skillCommandRef(requestID, executionID string) string {
	return "native:" + workids.Derived("", executionID+"/"+requestID)
}

func skillFingerprint(binding workskillv1.Binding, requestID, operation string, args json.RawMessage) (string, error) {
	return fingerprint("ParticipantSkill", struct {
		Binding   workskillv1.Binding
		RequestID string
		Operation string
		Args      json.RawMessage
	}{binding, requestID, operation, args})
}

func newReceiptID() string {
	var entropy [24]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(entropy[:])
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return raw
}

func privateSkillRequest(requestID string) bool {
	return strings.HasPrefix(requestID, nativeOpenCallPrefix) || strings.HasPrefix(requestID, nativeCloseCallPrefix) || strings.HasPrefix(requestID, nativeReceiptCallPrefix) || strings.HasPrefix(requestID, nativeToolCallPrefix) || strings.HasPrefix(requestID, nativeProjectCallPrefix) ||
		strings.HasPrefix(requestID, nativeMergeCallPrefix)
}

func actionTargetsEqual(state work.State, pending pendingSkillAction) bool {
	idx := -1
	for i, attempt := range state.Attempts {
		if attempt.ExecutionRequestID == pending.Binding.Ref.ExecutionRequestID {
			idx = i
			if attempt.ItemID != pending.AttemptItemID || attempt.Generation != pending.AttemptGeneration || attempt.Outcome != work.OutcomeOpen {
				return false
			}
			break
		}
	}
	if idx < 0 {
		return false
	}
	snapshot, ok := state.AttemptSnapshot(pending.Binding.Ref.ExecutionRequestID)
	if !ok || snapshot.ConfigRevision != pending.ConfigRevision || snapshot.SchemaKind != pending.SchemaKind || state.Work.ConfigRevision != pending.ConfigRevision {
		return false
	}
	for id, revision := range pending.TargetRevisions {
		item, ok := state.Item(id)
		if !ok || item.Revision != revision {
			return false
		}
	}
	return true
}

func (uc *Skills) finalizeTransition(ref string, rep workstate.ExecutionReport, nowMs int64, prepared prepared, tree acceptTree, facts *projectFacts) workstate.SkillTransition {
	return func(state work.State, session workstate.SkillSession) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
		meta, err := decodeSkillMetadata(session.Data)
		if err != nil {
			return state, nil, nil, session, nil, err
		}
		if !meta.Native {
			next, evs, outs, err := prepared.transition(state)
			return next, evs, outs, session, nil, err
		}
		meta.Closed = true
		response := completionReceipt(rep.ExecutionRequestID, work.CodeNativeCompletionMissing, "native CLI completed without preparing a Work action")
		if meta.Pending != nil {
			response.RequestID, response.ReceiptID = meta.Pending.RequestID, meta.Pending.ReceiptID
		}
		if response.ReceiptID == "" {
			return state, nil, nil, session, nil, errors.New("generate participant completion receipt id")
		}
		var next work.State
		var evs []work.Event
		var outs []work.Outgoing
		// The facts of a succeeded run (how its turn began, the size of its context) are noted before its completion, as for a plain result
		// (IMPL-072 A1, A2; live check of 17 November, defect 1). A report that is not judged goes through its prepared transition, which notes them itself.
		judged := rep.Status == workstate.ExecutionSucceeded && state.ResultDisposition(rep.ExecutionRequestID) == threadcore.DispositionJudge
		noted, notedEvs := state, []work.Event(nil)
		if judged {
			noted, notedEvs = noteRun(ref, rep, state)
		}
		switch {
		case !judged:
			next, evs, outs, err = prepared.transition(state)
			response = responseRefusal(response, "terminal_report_not_succeeded", "the staged Work action was not applied; the attempt did not complete successfully as current", "action", "", []string{workskillv1.OperationReceipt, workskillv1.OperationWorkList})
		case meta.Pending == nil:
			response = missingCompletionRecovery(response)
			next, evs, outs, err = nativeFailureCompletion(noted, ref, rep.ExecutionRequestID, response)
		case meta.Pending.Binding != meta.Binding || !actionTargetsEqual(state, *meta.Pending) || !meta.matchesProject(state, meta.Pending.AttemptItemID):
			response = responseRefusal(response, work.CodeNativeIntentStale, "a referenced task revision or attempt binding changed after prepare", actionField(meta.Pending.Action), actionTarget(meta.Pending.Action), []string{workskillv1.OperationReceipt, workskillv1.OperationWorkList, workskillv1.OperationRead, workskillv1.OperationPrepare})
			next, evs, outs, err = nativeFailureCompletion(noted, ref, rep.ExecutionRequestID, response)
		case projectResultSubmit(meta.Pending.Action) && !meta.provesProjectTree(tree):
			response = projectTreeRefusal(response)
			next, evs, outs, err = nativeFailureCompletion(noted, ref, rep.ExecutionRequestID, response)
		case meta.needsProjectSnapshot(meta.Pending.Action) && !tree.snapshot:
			response = responseRefusal(response, "project_snapshot_refused", "the project changes could not be recorded: "+tree.snapshotFailure, "action", "", nil)
			next, evs, outs, err = nativeFailureCompletion(noted, ref, rep.ExecutionRequestID, response)
		default:
			coverage := work.AcceptancePageCoverage{}
			// The participant is derived from the actual attempt, never from prepared action fields.
			for _, attempt := range state.Attempts {
				if attempt.ExecutionRequestID == rep.ExecutionRequestID {
					coverage = skillAcceptanceCoverage(session, state, attempt.ParticipantID, rep.ExecutionRequestID)
					break
				}
			}
			// The version of the tree the work core fixed before this report (IMPL-072 A7.5).
			coverage.TreeFixed, coverage.TreeDigest, coverage.Trees = rep.TreeFixed, rep.TreeDigest, tree.parts
			coverage.ProjectVersion, coverage.MergeCheck = tree.projectVersion, tree.mergeCheck
			coverage.DeliveryReviewBasis = tree.deliveryReviewBasis
			coverage.DeliveryReviewWatermark = tree.deliveryReviewWatermark
			if proof := tree.delivery; proof != nil && tree.fixed && proof.Version == tree.commit && proof.Fresh(nowMs) {
				coverage.Delivery = proof
			}
			next, evs, outs, err = applyProjectAction(noted, skillCommandRef(meta.Pending.RequestID, rep.ExecutionRequestID), rep.ExecutionRequestID, meta.Pending.Action, nowMs, coverage, *facts)
			if err != nil && work.IsRefusal(err) {
				response = refusalResponse(response, err, workskillv1.OperationPrepare, actionField(meta.Pending.Action), actionTarget(meta.Pending.Action))
				next, evs, outs, err = nativeFailureCompletion(noted, ref, rep.ExecutionRequestID, response)
			} else if err == nil {
				response.Status, response.Effect, response.Code, response.Message = workskillv1.StatusApplied, workskillv1.EffectCommitted, "", ""
				response.Recovery = nil
				response.Data = mustJSON(struct {
					State string `json:"state"`
				}{"committed"})
			}
		}
		if err != nil {
			return state, nil, nil, session, nil, err
		}
		evs = slices.Concat(notedEvs, evs)
		// Failed and cancelled attempts contribute no native coverage. A correction continue is an eligible completed turn.
		if rep.Status == workstate.ExecutionSucceeded && state.ResultDisposition(rep.ExecutionRequestID) == threadcore.DispositionJudge {
			coverage := work.AcceptancePageCoverage{}
			for _, attempt := range state.Attempts {
				if attempt.ExecutionRequestID == rep.ExecutionRequestID {
					coverage = skillAcceptanceCoverage(session, state, attempt.ParticipantID, rep.ExecutionRequestID)
					break
				}
			}
			next, evs = settleNativeCompletion(state, next, evs, ref, nowMs, coverage)
		}
		if meta.Pending != nil {
			updatePrepareReceipt(&session, meta.Pending.RequestID, response)
		} else {
			session.Calls = append(session.Calls, workstate.SkillCallReceipt{RequestID: response.RequestID, Fingerprint: "terminal", Response: mustJSON(response)})
		}
		session.Notices = append(session.Notices, workstate.SkillCallReceipt{RequestID: response.RequestID, Fingerprint: "terminal", Response: mustJSON(response)})
		meta.Pending = nil
		meta.FinalResponse = &response
		session.Data, err = encodeSkillMetadata(meta)
		return next, evs, outs, session, nil, err
	}
}

func settleNativeCompletion(prev, next work.State, evs []work.Event, ref string, nowMs int64, coverage work.AcceptancePageCoverage) (work.State, []work.Event) {
	after, more := next.Settle(prev, evs, work.SettleInput{CommandRef: ref, Origin: reportOrigin, NowMs: nowMs, AcceptanceCoverage: coverage})
	return after, append(evs, more...)
}

func nativeFailureCompletion(state work.State, ref, id string, response workskillv1.Response) (work.State, []work.Event, []work.Outgoing, error) {
	// A known no-effect refusal gets a bounded correction turn. Continue and coordination idle limits remain authoritative.
	if next, evs, outs, err := state.Continue(work.ContinueInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id}); err == nil {
		return next, evs, outs, nil
	}
	code := response.Code
	if !work.KnownRefusalCode(code) {
		code = work.CodeNativeIntentStale
	}
	return state.FailAttempt(work.FailAttemptInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Outcome: work.OutcomeFailed, Reason: work.ReasonInvalidActionOutput, Raw: terminalDiagnostic(response), RefusalCode: code})
}

func completionReceipt(executionRequestID, code, message string) workskillv1.Response {
	response := workskillv1.Response{
		RequestID: completionRequestID(executionRequestID), ReceiptID: newReceiptID(), Status: workskillv1.StatusRefused, Effect: workskillv1.EffectNone,
		Code: code, Message: message, Recovery: []string{workskillv1.OperationReceipt},
	}
	return response
}

func missingCompletionRecovery(response workskillv1.Response) workskillv1.Response {
	response.Field = "action"
	response.Recovery = []string{
		"First inspect this refusal with work_receipt using a new query request_id and original_request_id=" + response.RequestID + "; check earlier receipts and available saved results/evidence to establish what already happened.",
		"No Work completion was prepared. This does not undo or establish the absence of external effects: recover unknown outcomes before retrying them, and do not repeat completed external actions to fix this refusal.",
		"For an ordinary completed assignment, call work_prepare with a new request_id and action={\"action\":\"submit\",\"text\":\"<verified result, findings and limitations>\",\"evidence\":[\"<available evidence>\"]}; replace the example values with actual results. For unfinished or specialized work, prepare the appropriate action permitted by this turn, such as delegate, wait, ask or continue. End the CLI turn after pending; final prose alone does not submit the Work result.",
	}
	return response
}

func completionRequestID(executionRequestID string) string {
	digest := sha256.Sum256([]byte(executionRequestID))
	return "native-final:" + hex.EncodeToString(digest[:12])
}

func terminalDiagnostic(response workskillv1.Response) string {
	raw, _ := json.Marshal(struct {
		Message   string   `json:"message"`
		RequestID string   `json:"request_id"`
		ReceiptID string   `json:"receipt_id"`
		Code      string   `json:"code"`
		Recovery  []string `json:"recovery"`
	}{response.Message, response.RequestID, response.ReceiptID, response.Code, response.Recovery})
	return string(raw)
}

func updatePrepareReceipt(session *workstate.SkillSession, requestID string, final workskillv1.Response) {
	for i := range session.Calls {
		if session.Calls[i].RequestID == requestID {
			session.Calls[i].Response = mustJSON(final)
		}
	}
}
