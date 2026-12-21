package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// Participant protocol operations are private host callbacks, absent from the owner command tool.
const (
	// OpParticipantCall is a dedicated host callback on the private work socket. It is intentionally absent from
	// workv1.Request and generic Client.Do operations.
	OpParticipantCall  = "participant_call"
	OpParticipantOpen  = "participant_open"
	OpParticipantClose = "participant_close"
	// OpParticipantTool is the host callback of work_tool (IMPL-070 B5a, D-129): it runs a tool of the role of the bound attempt.
	// Like the others it is absent from workv1.Request and from the owner command tool.
	OpParticipantTool = "participant_tool"
)

// ParticipantTools runs the tool of a role an agent called, for the attempt the trusted host bound (D-129). The role is found
// from the attempt, never from the call.
type ParticipantTools interface {
	Call(context.Context, workskillv1.Binding, workskillv1.ToolCall) (workskillv1.ToolResponse, error)
}

type participantToolRequest struct {
	V       int                  `json:"v"`
	Op      string               `json:"op"`
	Binding workskillv1.Binding  `json:"binding"`
	Tool    workskillv1.ToolCall `json:"tool"`
}

// ParticipantSkills is the native attempt-bound use case. The binding arrives out of band from model-controlled Call args.
type ParticipantSkills interface {
	Open(context.Context, workskillv1.Binding, string, []string) (workskillv1.OpenResult, error)
	Call(context.Context, workskillv1.Binding, workskillv1.Call) (workskillv1.Response, error)
	Close(context.Context, workskillv1.Binding) error
}

type participantCallRequest struct {
	V       int                 `json:"v"`
	Op      string              `json:"op"`
	Binding workskillv1.Binding `json:"binding"`
	Call    workskillv1.Call    `json:"call"`
}

type participantLifecycleRequest struct {
	V                int                 `json:"v"`
	Op               string              `json:"op"`
	Binding          workskillv1.Binding `json:"binding"`
	CatalogVersion   string              `json:"catalog_version,omitempty"`
	SkillNames       []string            `json:"skill_names,omitempty"`
	Disposition      string              `json:"disposition,omitempty"`
	ProjectWorkspace bool                `json:"project_workspace,omitempty"`
}

type participantCallReply struct {
	V        int                   `json:"v"`
	Response *workskillv1.Response `json:"response,omitempty"`
	Error    *workv1.Error         `json:"error,omitempty"`
}

type participantToolReply struct {
	V        int                       `json:"v"`
	Response *workskillv1.ToolResponse `json:"response,omitempty"`
	Error    *workv1.Error             `json:"error,omitempty"`
}

type participantLifecycleReply struct {
	V          int                     `json:"v"`
	OK         bool                    `json:"ok,omitempty"`
	OpenResult *workskillv1.OpenResult `json:"open_result,omitempty"`
	Error      *workv1.Error           `json:"error,omitempty"`
}

// ParticipantCall forwards one host-authenticated native skill call. The generic owner request path never dispatches this
// operation; only the host callback adapter uses this explicit method.
func (s *Server) ParticipantCall(ctx context.Context, binding workskillv1.Binding, call workskillv1.Call) (workskillv1.Response, error) {
	if s.deps.ParticipantSkills == nil {
		return workskillv1.Response{}, errors.New("workapi: participant skills are unavailable")
	}
	if err := validateParticipantCall(binding, call); err != nil {
		return workskillv1.Response{}, err
	}
	resp, err := s.deps.ParticipantSkills.Call(ctx, binding, call)
	if err != nil {
		return workskillv1.Response{}, err
	}
	if err := validateParticipantResponse(call, resp); err != nil {
		return workskillv1.Response{}, err
	}
	return resp, nil
}

// OpenParticipant binds the trusted host callback to one native Work attempt before the CLI starts. It also returns the
// selected catalog and bounded notices the host should include in that attempt's authoritative context.
func (s *Server) OpenParticipant(ctx context.Context, binding workskillv1.Binding, catalogVersion string, skillNames []string) (workskillv1.OpenResult, error) {
	return s.openParticipant(ctx, binding, catalogVersion, skillNames, false)
}

func (s *Server) openParticipant(ctx context.Context, binding workskillv1.Binding, catalogVersion string, skillNames []string, projectWorkspace bool) (workskillv1.OpenResult, error) {
	if s.deps.ParticipantSkills == nil {
		return workskillv1.OpenResult{}, errors.New("workapi: participant skills are unavailable")
	}
	if err := validateBinding(binding); err != nil || catalogVersion == "" || len(catalogVersion) > 128 || len(skillNames) == 0 || len(skillNames) > 64 {
		return workskillv1.OpenResult{}, errInvalidPayload
	}
	if projectWorkspace {
		skills, ok := s.deps.ParticipantSkills.(interface {
			OpenProject(context.Context, workskillv1.Binding, string, []string) (workskillv1.OpenResult, error)
		})
		if !ok {
			return workskillv1.OpenResult{}, errInvalidPayload
		}
		return skills.OpenProject(ctx, binding, catalogVersion, append([]string(nil), skillNames...))
	}
	return s.deps.ParticipantSkills.Open(ctx, binding, catalogVersion, append([]string(nil), skillNames...))
}

// CloseParticipant revokes native callbacks for one host binding. It is not evidence that the CLI completed successfully;
// only a trusted terminal execution report finalizes a staged action.
func (s *Server) CloseParticipant(ctx context.Context, binding workskillv1.Binding) error {
	if s.deps.ParticipantSkills == nil {
		return errors.New("workapi: participant skills are unavailable")
	}
	if err := validateBinding(binding); err != nil {
		return err
	}
	return s.deps.ParticipantSkills.Close(ctx, binding)
}

// CloseParticipantUnstarted records the trusted prelaunch no-send disposition. It is a private host API, never a model
// tool argument; an ordinary revoke or unknown stop cannot later be upgraded to this permission.
func (s *Server) CloseParticipantUnstarted(ctx context.Context, binding workskillv1.Binding) error {
	if err := validateBinding(binding); err != nil {
		return err
	}
	closer, ok := s.deps.ParticipantSkills.(interface {
		CloseUnstarted(context.Context, workskillv1.Binding) error
	})
	if !ok {
		return errors.New("workapi: prelaunch native close is unavailable")
	}
	return closer.CloseUnstarted(ctx, binding)
}

// validateParticipantCall checks only representation bounds; authorization and current-attempt checks belong to the
// runtime, which derives the participant and schema from the work state.
func validateParticipantCall(binding workskillv1.Binding, call workskillv1.Call) error {
	if err := validateBinding(binding); err != nil {
		return err
	}
	if binding.HostGeneration <= 0 || call.RequestID == "" || len(call.RequestID) > workskillv1.MaxRequestIDBytes || checkText(call.RequestID, workskillv1.MaxRequestIDBytes) != nil || len(call.Args) > workskillv1.MaxCallArgsBytes {
		return errInvalidPayload
	}
	if len(bytes.TrimSpace(call.Args)) > 0 && bytes.TrimSpace(call.Args)[0] != '{' {
		return errInvalidPayload
	}
	switch call.Operation {
	case workskillv1.OperationWorkList, workskillv1.OperationRead, workskillv1.OperationReceipt, workskillv1.OperationSend,
		workskillv1.OperationCondition, workskillv1.OperationPrepare, workskillv1.OperationCancel:
		return nil
	default:
		return errUnknownOp
	}
}

func validateBinding(binding workskillv1.Binding) error {
	for _, value := range []string{binding.Ref.WorkID, binding.Ref.ExecutionRequestID, binding.HostAttemptID, binding.HostFence} {
		if err := checkText(value, workv1.MaxIDBytes); value == "" || err != nil {
			return errInvalidPayload
		}
	}
	if binding.HostGeneration <= 0 {
		return errInvalidPayload
	}
	return nil
}

func validateParticipantResponse(call workskillv1.Call, resp workskillv1.Response) error {
	if resp.RequestID != call.RequestID || resp.ReceiptID == "" {
		return errBadParticipantAnswer
	}
	switch resp.Status {
	case workskillv1.StatusApplied, workskillv1.StatusPending, workskillv1.StatusRefused, workskillv1.StatusUnknown:
	default:
		return errBadParticipantAnswer
	}
	switch resp.Effect {
	case workskillv1.EffectNone, workskillv1.EffectCommitted, workskillv1.EffectUnknown:
	default:
		return errBadParticipantAnswer
	}
	if len(resp.Data) > workskillv1.MaxCallArgsBytes*4 {
		return ErrAnswerTooLarge
	}
	return nil
}

var errBadParticipantAnswer = errors.New("workapi: participant skill answer does not fit the protocol")

// participantAnswer handles the dedicated host callback envelope before generic workv1 decoding.
func (s *Server) participantAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	var probe struct {
		Op string `json:"op"`
	}
	if json.Unmarshal(body, &probe) != nil || probe.Op != OpParticipantCall {
		return nil, false
	}
	var req participantCallRequest
	if err := decodeStrict(body, &req); err != nil || req.V != workskillv1.Version || req.Op != OpParticipantCall {
		return marshalParticipantReply(participantCallReply{V: workskillv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the participant call does not fit the protocol"}}), true
	}
	resp, err := s.ParticipantCall(ctx, req.Binding, req.Call)
	if err != nil {
		return marshalParticipantReply(participantCallReply{V: workskillv1.Version, Error: failure(err)}), true
	}
	return marshalParticipantReply(participantCallReply{V: workskillv1.Version, Response: &resp}), true
}

func (s *Server) participantLifecycleAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	var probe struct {
		Op string `json:"op"`
	}
	if json.Unmarshal(body, &probe) != nil || (probe.Op != OpParticipantOpen && probe.Op != OpParticipantClose) {
		return nil, false
	}
	var req participantLifecycleRequest
	if err := decodeStrict(body, &req); err != nil || req.V != workskillv1.Version || req.Op != probe.Op {
		return marshalParticipantLifecycleReply(participantLifecycleReply{V: workskillv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the participant lifecycle call does not fit the protocol"}}), true
	}
	if req.Op == OpParticipantOpen && req.Disposition != "" || req.Op == OpParticipantClose && (req.ProjectWorkspace || req.Disposition != "" && req.Disposition != "not_started") {
		return marshalParticipantLifecycleReply(participantLifecycleReply{V: workskillv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the host close disposition is invalid"}}), true
	}
	if req.Op == OpParticipantOpen {
		opened, err := s.openParticipant(ctx, req.Binding, req.CatalogVersion, req.SkillNames, req.ProjectWorkspace)
		if err != nil {
			return marshalParticipantLifecycleReply(participantLifecycleReply{V: workskillv1.Version, Error: failure(err)}), true
		}
		return marshalParticipantLifecycleReply(participantLifecycleReply{V: workskillv1.Version, OK: true, OpenResult: &opened}), true
	}
	var closeErr error
	if req.Disposition == "not_started" {
		closeErr = s.CloseParticipantUnstarted(ctx, req.Binding)
	} else {
		closeErr = s.CloseParticipant(ctx, req.Binding)
	}
	if err := closeErr; err != nil {
		return marshalParticipantLifecycleReply(participantLifecycleReply{V: workskillv1.Version, Error: failure(err)}), true
	}
	return marshalParticipantLifecycleReply(participantLifecycleReply{V: workskillv1.Version, OK: true}), true
}

func marshalParticipantReply(reply participantCallReply) []byte {
	raw, err := json.Marshal(reply)
	if err != nil {
		return []byte(`{"v":1,"error":{"code":"internal","message":"internal error"}}`)
	}
	return raw
}

func marshalParticipantLifecycleReply(reply participantLifecycleReply) []byte {
	raw, err := json.Marshal(reply)
	if err != nil {
		return []byte(`{"v":1,"error":{"code":"internal","message":"internal error"}}`)
	}
	return raw
}

// ParticipantCall sends a host-held attempt binding and native skill call over the private callback route. Transport
// failures, including timeout or disconnect, are returned as errors; a participant refusal is a typed Response.
func (c *Client) ParticipantCall(ctx context.Context, binding workskillv1.Binding, call workskillv1.Call) (workskillv1.Response, error) {
	if err := validateParticipantCall(binding, call); err != nil {
		return workskillv1.Response{}, err
	}
	body, err := json.Marshal(participantCallRequest{V: workskillv1.Version, Op: OpParticipantCall, Binding: binding, Call: call})
	if err != nil {
		return workskillv1.Response{}, fmt.Errorf("encode participant call: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return workskillv1.Response{}, err
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return workskillv1.Response{}, errBadParticipantAnswer
	}
	var reply participantCallReply
	if err := decodeStrict(raw, &reply); err != nil {
		return workskillv1.Response{}, fmt.Errorf("%w: %w", errBadParticipantAnswer, err)
	}
	if reply.V != workskillv1.Version {
		return workskillv1.Response{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return workskillv1.Response{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Response == nil {
		return workskillv1.Response{}, errBadParticipantAnswer
	}
	if err := validateParticipantResponse(call, *reply.Response); err != nil {
		return workskillv1.Response{}, err
	}
	return *reply.Response, nil
}

// OpenParticipant opens the native callback before provider launch and returns recent same-participant recovery notices.
func (c *Client) OpenParticipant(ctx context.Context, binding workskillv1.Binding, catalogVersion string, skillNames []string) (workskillv1.OpenResult, error) {
	return c.openParticipant(ctx, binding, catalogVersion, skillNames, false)
}

// OpenProjectParticipant opens the callback for a host that can enforce project workspaces, which the Work core must advertise.
func (c *Client) OpenProjectParticipant(ctx context.Context, binding workskillv1.Binding, catalogVersion string, skillNames []string) (workskillv1.OpenResult, error) {
	return c.openParticipant(ctx, binding, catalogVersion, skillNames, true)
}

func (c *Client) openParticipant(ctx context.Context, binding workskillv1.Binding, catalogVersion string, skillNames []string, projectWorkspace bool) (workskillv1.OpenResult, error) {
	if err := validateBinding(binding); err != nil || catalogVersion == "" || len(catalogVersion) > 128 || len(skillNames) == 0 || len(skillNames) > 64 {
		return workskillv1.OpenResult{}, errInvalidPayload
	}
	reply, err := c.lifecycle(ctx, participantLifecycleRequest{V: workskillv1.Version, Op: OpParticipantOpen, Binding: binding, CatalogVersion: catalogVersion, SkillNames: skillNames, ProjectWorkspace: projectWorkspace})
	if err != nil {
		return workskillv1.OpenResult{}, err
	}
	if reply.OpenResult == nil || reply.OpenResult.CatalogVersion != catalogVersion || !sameStrings(reply.OpenResult.SkillNames, skillNames) {
		return workskillv1.OpenResult{}, errBadParticipantAnswer
	}
	return *reply.OpenResult, nil
}

// CloseParticipant revokes the binding at the work core; it never asserts terminal success.
func (c *Client) CloseParticipant(ctx context.Context, binding workskillv1.Binding) error {
	if err := validateBinding(binding); err != nil {
		return err
	}
	reply, err := c.lifecycle(ctx, participantLifecycleRequest{V: workskillv1.Version, Op: OpParticipantClose, Binding: binding})
	if err != nil {
		return err
	}
	if reply.OpenResult != nil || !reply.OK {
		return errBadParticipantAnswer
	}
	return nil
}

// CloseParticipantUnstarted sends the host-only proof that this binding's provider CLI was never launched.
func (c *Client) CloseParticipantUnstarted(ctx context.Context, binding workskillv1.Binding) error {
	if err := validateBinding(binding); err != nil {
		return err
	}
	reply, err := c.lifecycle(ctx, participantLifecycleRequest{V: workskillv1.Version, Op: OpParticipantClose, Binding: binding, Disposition: "not_started"})
	if err != nil {
		return err
	}
	if reply.OpenResult != nil || !reply.OK {
		return errBadParticipantAnswer
	}
	return nil
}

func (c *Client) lifecycle(ctx context.Context, req participantLifecycleRequest) (participantLifecycleReply, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return participantLifecycleReply{}, fmt.Errorf("encode participant lifecycle call: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return participantLifecycleReply{}, err
	}
	var reply participantLifecycleReply
	if err := decodeStrict(raw, &reply); err != nil {
		return participantLifecycleReply{}, fmt.Errorf("%w: %w", errBadParticipantAnswer, err)
	}
	if reply.V != workskillv1.Version {
		return participantLifecycleReply{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return participantLifecycleReply{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	return reply, nil
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// validateToolCall checks only the representation bounds of a tool call; the work core decides the rest.
func validateToolCall(binding workskillv1.Binding, call workskillv1.ToolCall) error {
	if err := validateBinding(binding); err != nil || binding.HostGeneration <= 0 {
		return errInvalidPayload
	}
	if call.Name == "" || len(call.Name) > workskillv1.MaxToolName || len(call.Arguments) > workskillv1.MaxToolCallArguments {
		return errInvalidPayload
	}
	if call.NativeImageStage != "" && call.Name != workskillv1.GenerateImageTool {
		return errInvalidPayload
	}
	switch call.NativeImageStage {
	case "", workskillv1.NativeImageReserve:
		if len(call.GeneratedImage) != 0 {
			return errInvalidPayload
		}
	case workskillv1.NativeImageComplete:
		if len(call.GeneratedImage) == 0 || len(call.GeneratedImage) > attachment.GeneratedImageLimit {
			return errInvalidPayload
		}
	default:
		return errInvalidPayload
	}
	for name, value := range call.Arguments {
		if name == "" || len(name) > workskillv1.MaxToolArgumentName || len(value) > workskillv1.MaxToolArgumentValueBytes {
			return errInvalidPayload
		}
	}
	return nil
}

func isNativeImageCompletion(raw []byte) bool {
	var probe struct {
		Op   string `json:"op"`
		Tool struct {
			Name  string `json:"name"`
			Stage string `json:"native_image_stage"`
		} `json:"tool"`
	}
	return json.Unmarshal(raw, &probe) == nil && probe.Op == OpParticipantTool &&
		probe.Tool.Name == workskillv1.GenerateImageTool && probe.Tool.Stage == workskillv1.NativeImageComplete
}

func validateToolResponse(resp workskillv1.ToolResponse) error {
	if resp.Status != workskillv1.StatusApplied && resp.Status != workskillv1.StatusRefused {
		return errBadParticipantAnswer
	}
	switch resp.Effect {
	case workskillv1.EffectNone, workskillv1.EffectUnknown:
	case workskillv1.EffectCommitted:
		if resp.Status != workskillv1.StatusApplied || resp.Image != nil {
			return errBadParticipantAnswer
		}
	default:
		return errBadParticipantAnswer
	}
	if len(resp.Data) > workskillv1.MaxToolOutputData {
		return ErrAnswerTooLarge
	}
	if resp.NativeImageGranted && (resp.Status != workskillv1.StatusApplied || resp.Effect != workskillv1.EffectNone ||
		resp.Image != nil || len(resp.Data) != 0) {
		return errBadParticipantAnswer
	}
	if resp.Image != nil && (resp.Status != workskillv1.StatusApplied || resp.Image.MIMEType != "image/png" ||
		len(resp.Image.Data) == 0 || len(resp.Image.Data) > workskillv1.MaxToolImageBytes) {
		return errBadParticipantAnswer
	}
	return nil
}

// ParticipantTool forwards one host-authenticated call of work_tool. Only the explicit host callback adapter uses it.
func (s *Server) ParticipantTool(ctx context.Context, binding workskillv1.Binding, call workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	if s.deps.ParticipantTools == nil {
		return workskillv1.ToolResponse{}, errors.New("workapi: the tools of the roles are unavailable")
	}
	if err := validateToolCall(binding, call); err != nil {
		return workskillv1.ToolResponse{}, err
	}
	resp, err := s.deps.ParticipantTools.Call(ctx, binding, call)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	if err := validateToolResponse(resp); err != nil {
		return workskillv1.ToolResponse{}, err
	}
	return resp, nil
}

// isToolOp reports whether a request body is the callback of work_tool, which a run may keep open longer than other requests.
func isToolOp(body []byte) bool {
	var probe struct {
		Op string `json:"op"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Op == OpParticipantTool
}

func (s *Server) participantToolAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	if !isToolOp(body) {
		return nil, false
	}
	var req participantToolRequest
	if err := decodeStrict(body, &req); err != nil || req.V != workskillv1.Version || req.Op != OpParticipantTool {
		return marshalParticipantToolReply(participantToolReply{V: workskillv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the tool call does not fit the protocol"}}), true
	}
	resp, err := s.ParticipantTool(ctx, req.Binding, req.Tool)
	if err != nil {
		return marshalParticipantToolReply(participantToolReply{V: workskillv1.Version, Error: failure(err)}), true
	}
	return marshalParticipantToolReply(participantToolReply{V: workskillv1.Version, Response: &resp}), true
}

// ParticipantTool sends a host-held attempt binding and a call of work_tool over the private callback route. The client's
// timeout must cover the run of a tool.
func (c *Client) ParticipantTool(ctx context.Context, binding workskillv1.Binding, call workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	if err := validateToolCall(binding, call); err != nil {
		return workskillv1.ToolResponse{}, err
	}
	body, err := json.Marshal(participantToolRequest{V: workskillv1.Version, Op: OpParticipantTool, Binding: binding, Tool: call})
	if err != nil {
		return workskillv1.ToolResponse{}, fmt.Errorf("encode tool call: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	var reply participantToolReply
	if err := decodeStrict(raw, &reply); err != nil {
		return workskillv1.ToolResponse{}, fmt.Errorf("%w: %w", errBadParticipantAnswer, err)
	}
	if reply.V != workskillv1.Version {
		return workskillv1.ToolResponse{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return workskillv1.ToolResponse{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Response == nil {
		return workskillv1.ToolResponse{}, errBadParticipantAnswer
	}
	if err := validateToolResponse(*reply.Response); err != nil {
		return workskillv1.ToolResponse{}, err
	}
	return *reply.Response, nil
}

func marshalParticipantToolReply(reply participantToolReply) []byte {
	raw, err := json.Marshal(reply)
	if err != nil {
		raw, _ = json.Marshal(participantToolReply{V: workskillv1.Version, Error: &workv1.Error{Code: workv1.CodeInternal, Message: "the local tool result could not be encoded"}})
	}
	return raw
}
