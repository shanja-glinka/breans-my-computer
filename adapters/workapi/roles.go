package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// OpDuty accepts a duty event of the work as a message of the system origin (IMPL-067 B4 N7). Its payload is a
// dutyPayload; the command id is derived from the event id, so the request needs none. It is an operation of this
// transport and not of package workv1, which is the shared format of the other operations.
const OpDuty = "duty"

// OpPing asks whether the work core serves requests (IMPL-067 B5c-2): it takes no payload and no work id, reads the catalog
// of works from the store without writing anything, and answers an empty document at once, or the refusal when the store
// cannot be read. The host worker of this computer asks it to know that the core, and not only its socket, answers. It is
// an operation of this transport and not of package workv1.
const OpPing = "ping"

// Codes of the B4 operations that are not domain refusals.
const (
	// CodeNoDuty reports a duty event for a work in which no participant holds a role marked for duty.
	CodeNoDuty = "no_duty"
	// CodeWorkspaceUnusable reports a work folder that no longer passes its check; the message names the reason word
	// only, never the folder.
	CodeWorkspaceUnusable = "workspace_unusable"
	// CodeRegistrationPending reports a re-registration that waits for the registration of the previous revision to
	// reach Core.
	CodeRegistrationPending = "registration_pending"
)

// maxConflictMessage bounds the reason of a conflict that an answer carries.
const maxConflictMessage = 512

// registerPayload is the payload of the register operation. It is the configuration of workv1.WorkConfig, and may
// instead name the assembly revision the work is registered with (B4 item 4): then the participants, roles and
// representative come from Core, owner_id is the owner of the work and limits are optional. Workspace is the work folder
// path and is read by the work core only; it is allowed with an assembly.
type registerPayload struct {
	workv1.WorkConfig
	Assembly              string                         `json:"assembly,omitempty"`
	Workspace             string                         `json:"workspace,omitempty"`
	PolicyChange          *workstate.ServicePolicyChange `json:"policy_change,omitempty"`
	LocalCooperatorChange *localCooperatorChange         `json:"local_cooperator_change,omitempty"`
}

type localCooperatorChange struct {
	PreviousRevision string `json:"previous_revision"`
	ParticipantID    string `json:"participant_id"`
}

// LocalCooperatorPayload builds the owner's explicit change of local cooperator.
func LocalCooperatorPayload(owner, revision, previous, participant string) any {
	p := registerPayload{LocalCooperatorChange: &localCooperatorChange{PreviousRevision: previous, ParticipantID: participant}}
	p.OwnerID, p.ConfigRevision = owner, revision
	return p
}

// RegisterPayload builds the payload of an assembly registration for the client: the owner, the revision, the optional
// folder path and the optional limits.
func RegisterPayload(owner, assembly, workspace string, limits workv1.Limits) any {
	return registerPayload{OwnerID: owner, Limits: limits, Assembly: assembly, Workspace: workspace}
}

// dutyPayload is the payload of OpDuty.
type dutyPayload struct {
	EventID string `json:"event_id"`
	Text    string `json:"text"`
}

// DutyPayload builds the payload of a duty event for the client.
func DutyPayload(eventID, text string) any { return dutyPayload{EventID: eventID, Text: text} }

// workspacePayload is the payload of workv1.OpWorkspace: the container id Core gave the work.
type workspacePayload struct {
	ContainerID string               `json:"container_id"`
	Project     *workskillv1.Binding `json:"project,omitempty"`
	Mode        string               `json:"mode,omitempty"`
}

func isProjectWorkspaceOp(body []byte) bool {
	var probe struct {
		Op      string `json:"op"`
		Payload struct {
			Project *json.RawMessage `json:"project"`
		} `json:"payload"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Op == workv1.OpWorkspace && probe.Payload.Project != nil
}

// WorkspacePayload builds the payload of the workspace operation for the client.
func WorkspacePayload(containerID string) any { return workspacePayload{ContainerID: containerID} }

// workspaceReply is the answer of workv1.OpWorkspace. It carries the same version and error fields as a
// workv1.Response, and the answer in Workspace.
type workspaceReply struct {
	V         int                     `json:"v"`
	Workspace *workv1.WorkspaceAnswer `json:"workspace,omitempty"`
	Error     *workv1.Error           `json:"error,omitempty"`
}

// AssemblyRegistrar registers a work from an assembly revision. The assembly use case of package workruntime implements it.
type AssemblyRegistrar interface {
	Execute(ctx context.Context, req workruntime.RegisterAssemblyRequest) (workruntime.CommandResult, error)
}

// Duties accepts a duty event. The duty use case of package workruntime implements it.
type Duties interface {
	Execute(ctx context.Context, req workruntime.DutyRequest) (workruntime.CommandResult, error)
}

// Workspaces answers which folder a work uses. The workspace use case of package workruntime implements it.
type Workspaces interface {
	Execute(ctx context.Context, req workruntime.WorkspaceRequest) (workruntime.WorkspaceResult, error)
}

// registerAssembly runs the register operation for an assembly revision. A work core with no link to Core refuses it.
func (s *Server) registerAssembly(ctx context.Context, req workv1.Request, p registerPayload) workv1.Response {
	if s.deps.Assemblies == nil {
		return failed(workv1.CodeInvalidRequest, "an assembly registration needs the link to Core; start the work core with --executor=core")
	}
	if len(p.Participants) != 0 || p.RepresentativeID != "" || p.ConfigRevision != "" || p.OwnerID == "" {
		return failed(workv1.CodeInvalidRequest, "an assembly registration names the owner and the assembly only")
	}
	res, err := s.deps.Assemblies.Execute(ctx, workruntime.RegisterAssemblyRequest{
		WorkID: req.WorkID, CommandID: req.CommandID, OwnerID: p.OwnerID, Revision: p.Assembly, Workspace: p.Workspace,
		MaxParallel: p.Limits.MaxParallelPerParticipant, MaxAttempts: p.Limits.MaxAttempts,
	})
	if err != nil {
		if refused, ok := errors.AsType[*workstate.RefusedError](err); ok {
			code := refused.Reason
			if code == "" || checkID(code) != nil {
				code = workv1.CodeInternal
			}
			return workv1.Response{V: workv1.Version, Error: &workv1.Error{Code: code, Message: "Core refused the assembly revision"}}
		}
		if fe, ok := errors.AsType[*workruntime.FolderError](err); ok {
			return workv1.Response{V: workv1.Version, Error: &workv1.Error{Code: CodeWorkspaceUnusable, Message: "the work folder is refused: " + fe.Reason}}
		}
		if errors.Is(err, workruntime.ErrRegistrationPending) {
			return workv1.Response{V: workv1.Version, Error: &workv1.Error{Code: CodeRegistrationPending, Message: "the registration of the current revision is not delivered to Core yet; repeat the command later"}}
		}
		if errors.Is(err, work.ErrConflict) {
			// A conflict of a re-registration names the participant or the item that holds the old revision in place; an
			// error from the store carries the sentinel only, and the reason is in the text of the error.
			resp := commandReply(res, err, commandPayload{})
			if resp.Error != nil && resp.Error.Code == "conflict" {
				resp.Error.Message = conflictMessage(err)
			}
			return resp
		}
	}
	return commandReply(res, err, commandPayload{})
}

// conflictMessage returns the reason of a conflict error: the text of the error, cut to the bound of a reason. It names
// ids of the work and never a path.
func conflictMessage(err error) string {
	msg := err.Error()
	if len(msg) > maxConflictMessage {
		msg = strings.ToValidUTF8(msg[:maxConflictMessage], "")
	}
	return msg
}

// duty runs OpDuty: the event becomes a message to the duty slot of the work.
func (s *Server) duty(ctx context.Context, req workv1.Request) workv1.Response {
	var p dutyPayload
	if err := decodeStrict(req.Payload, &p); err != nil || checkID(p.EventID) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	if s.deps.Duty == nil {
		return failed(workv1.CodeInvalidRequest, "the duty operation is not available")
	}
	res, err := s.deps.Duty.Execute(ctx, workruntime.DutyRequest{WorkID: req.WorkID, EventID: p.EventID, Text: p.Text})
	if errors.Is(err, workruntime.ErrNoDuty) {
		return failed(CodeNoDuty, "the work has no participant with a duty role")
	}
	return commandReply(res, err, commandPayload{})
}

// workspace runs workv1.OpWorkspace: it answers the host worker of this computer which folder belongs to a work. The
// caller is the host worker of the same OS user (the peer check of every connection), the folder is checked again for
// this call, and the answer holds the real path and the mode. A refusal names a reason word and never a path.
func (s *Server) workspace(ctx context.Context, req workv1.Request) []byte {
	var p workspacePayload
	if err := decodeStrict(req.Payload, &p); err != nil || checkID(p.ContainerID) != nil || p.ContainerID == "" ||
		p.Project != nil && validateBinding(*p.Project) != nil || p.Project == nil && p.Mode != "" {
		return encodeReply(workspaceReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the payload does not fit the operation"}})
	}
	if s.deps.Workspaces == nil {
		return encodeReply(workspaceReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the workspace operation is not available"}})
	}
	got, err := s.deps.Workspaces.Execute(ctx, workruntime.WorkspaceRequest{ContainerID: p.ContainerID, Project: p.Project, Mode: p.Mode})
	if err != nil {
		return encodeReply(workspaceReply{V: workv1.Version, Error: workspaceFailure(err)})
	}
	return encodeReply(workspaceReply{V: workv1.Version, Workspace: &workv1.WorkspaceAnswer{RealPath: got.RealPath, Mode: got.Mode, Generation: got.Generation, Unprepared: got.Unprepared}})
}

// workspaceFailure maps an error of the workspace use case to a protocol error with a fixed sentence.
func workspaceFailure(err error) *workv1.Error {
	if fe, ok := errors.AsType[*workruntime.FolderError](err); ok {
		return &workv1.Error{Code: CodeWorkspaceUnusable, Message: "the work folder is refused: " + fe.Reason}
	}
	if errors.Is(err, workruntime.ErrNoFolder) {
		return &workv1.Error{Code: workv1.CodeUnknownWork, Message: workstate.ErrUnknownWork.Error()}
	}
	if errors.Is(err, workruntime.ErrFolderGate) {
		return &workv1.Error{Code: CodeWorkspaceUnusable, Message: "the work folder is refused: folder_unavailable"}
	}
	return failure(err)
}
