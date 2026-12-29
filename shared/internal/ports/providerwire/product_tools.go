package providerwire

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// ToolCall projects every selection field; it neither validates nor grants access.
func ToolCall(c producttools.Call) toolv1.Call { return toolv1.Call(c) }

// ToolCallFrom restores a domain selection for the existing admission owner.
func ToolCallFrom(c toolv1.Call) producttools.Call { return producttools.Call(c) }

// ToolFile retains canonical descriptor field names, order and values.
func ToolFile(f contextstate.File) toolv1.File { return toolv1.File(f) }

// ToolFileFrom restores the exact source-owned descriptor.
func ToolFileFrom(f toolv1.File) contextstate.File { return contextstate.File(f) }

func projectSlice[A, B any](in []A, project func(A) B) []B {
	if in == nil {
		return nil
	}
	out := make([]B, len(in))
	for i := range in {
		out[i] = project(in[i])
	}
	return out
}

func projectPointer[A, B any](in *A, project func(A) B) *B {
	if in == nil {
		return nil
	}
	out := project(*in)
	return &out
}

func toolMessage(m contextstate.MessageData) toolv1.Message {
	return toolv1.Message{ID: m.ID, ThreadID: m.ThreadID, AuthorID: m.AuthorID, AuthorKind: m.AuthorKind, AuthorName: m.AuthorName, ParentID: m.ParentID, CycleID: m.CycleID, Text: m.Text, Round: m.Round, Version: m.Version, CreatedAt: m.CreatedAt, Files: projectSlice(m.Files, ToolFile)}
}

func toolMessageFrom(m toolv1.Message) contextstate.MessageData {
	return contextstate.MessageData{ID: m.ID, ThreadID: m.ThreadID, AuthorID: m.AuthorID, AuthorKind: m.AuthorKind, AuthorName: m.AuthorName, ParentID: m.ParentID, CycleID: m.CycleID, Text: m.Text, Round: m.Round, Version: m.Version, CreatedAt: m.CreatedAt, Files: projectSlice(m.Files, ToolFileFrom)}
}

func toolResource(r contextstate.ToolResource) toolv1.Resource {
	return toolv1.Resource{Source: toolv1.Source(r.Source), Author: r.Author, AuthorKind: r.AuthorKind, ParentID: r.ParentID, CreatedAt: r.CreatedAt, Files: projectSlice(r.Files, ToolFile)}
}

func toolResourceFrom(r toolv1.Resource) contextstate.ToolResource {
	return contextstate.ToolResource{Source: contextstate.Source(r.Source), Author: r.Author, AuthorKind: r.AuthorKind, ParentID: r.ParentID, CreatedAt: r.CreatedAt, Files: projectSlice(r.Files, ToolFileFrom)}
}

// ToolResult projects bounded content without reserializing bytes or timestamps.
func ToolResult(r producttools.Result) toolv1.Result {
	return toolv1.Result{Voice: r.Voice, Resources: projectSlice(r.Resources, toolResource), NextCursor: r.NextCursor, Truncated: r.Truncated, Source: projectPointer(r.Source, func(s contextstate.Source) toolv1.Source { return toolv1.Source(s) }), Message: projectPointer(r.Message, toolMessage), File: projectPointer(r.File, ToolFile), Data: r.Data, MIME: r.MIME, Status: r.Status, Reason: r.Reason, LocalPath: r.LocalPath, Representation: r.Representation, Memory: projectSlice(r.Memory, func(m producttools.MemoryOutcome) toolv1.MemoryOutcome { return toolv1.MemoryOutcome(m) })}
}

// ToolResultFrom restores selected values without changing nil/empty or digest semantics.
func ToolResultFrom(r toolv1.Result) producttools.Result {
	return producttools.Result{Voice: r.Voice, Resources: projectSlice(r.Resources, toolResourceFrom), NextCursor: r.NextCursor, Truncated: r.Truncated, Source: projectPointer(r.Source, func(s toolv1.Source) contextstate.Source { return contextstate.Source(s) }), Message: projectPointer(r.Message, toolMessageFrom), File: projectPointer(r.File, ToolFileFrom), Data: r.Data, MIME: r.MIME, Status: r.Status, Reason: r.Reason, LocalPath: r.LocalPath, Representation: r.Representation, Memory: projectSlice(r.Memory, func(m toolv1.MemoryOutcome) producttools.MemoryOutcome { return producttools.MemoryOutcome(m) })}
}

// WorkScope projects the frozen reference, preserving absent legacy scopes.
func WorkScope(s *producttools.WorkScopeRef) *toolv1.WorkScopeRef {
	return projectPointer(s, func(s producttools.WorkScopeRef) toolv1.WorkScopeRef { return toolv1.WorkScopeRef(s) })
}

// WorkScopeFrom restores the source-owned reference for domain admission.
func WorkScopeFrom(s *toolv1.WorkScopeRef) *producttools.WorkScopeRef {
	return projectPointer(s, func(s toolv1.WorkScopeRef) producttools.WorkScopeRef { return producttools.WorkScopeRef(s) })
}

// WorkAuthority projects only the authority already derived by its owner.
func WorkAuthority(a producttools.WorkAuthority) toolv1.WorkAuthority {
	return toolv1.WorkAuthority{ActorKind: a.ActorKind, ConversationID: a.ConversationID, TaskID: a.TaskID, SourceMessageID: a.SourceMessageID, RequesterID: a.RequesterID, AgentID: a.AgentID, SessionID: a.SessionID, HostCommandID: a.HostCommandID, HostID: a.HostID, PrincipalID: a.PrincipalID, Executor: a.Executor, Profile: a.Profile, Workspace: a.Workspace, NativeSessionID: a.NativeSessionID, NativeTurnID: a.NativeTurnID, Scope: toolv1.WorkScopeRef(a.Scope)}
}

// WorkAuthorityFrom restores values for the existing authority validation owner.
func WorkAuthorityFrom(a toolv1.WorkAuthority) producttools.WorkAuthority {
	return producttools.WorkAuthority{ActorKind: a.ActorKind, ConversationID: a.ConversationID, TaskID: a.TaskID, SourceMessageID: a.SourceMessageID, RequesterID: a.RequesterID, AgentID: a.AgentID, SessionID: a.SessionID, HostCommandID: a.HostCommandID, HostID: a.HostID, PrincipalID: a.PrincipalID, Executor: a.Executor, Profile: a.Profile, Workspace: a.Workspace, NativeSessionID: a.NativeSessionID, NativeTurnID: a.NativeTurnID, Scope: producttools.WorkScopeRef(a.Scope)}
}

// WorkQuery projects input identity; HostID retains its excluded JSON tag.
func WorkQuery(q producttools.WorkQuery) toolv1.WorkQuery {
	return toolv1.WorkQuery{HostID: q.HostID, SessionID: q.SessionID, HostCommandID: q.HostCommandID, TaskID: q.TaskID, NativeTurnID: q.NativeTurnID, ScopeDigest: q.ScopeDigest, Call: ToolCall(q.Call)}
}

// WorkQueryFrom restores input identity after authenticated host proof assignment.
func WorkQueryFrom(q toolv1.WorkQuery) producttools.WorkQuery {
	return producttools.WorkQuery{HostID: q.HostID, SessionID: q.SessionID, HostCommandID: q.HostCommandID, TaskID: q.TaskID, NativeTurnID: q.NativeTurnID, ScopeDigest: q.ScopeDigest, Call: ToolCallFrom(q.Call)}
}

// ToolTraces projects compact receipts without resource bodies or authority changes.
func ToolTraces(in []producttools.Trace) []toolv1.Trace {
	return projectSlice(in, func(t producttools.Trace) toolv1.Trace {
		return toolv1.Trace{Type: t.Type, Call: ToolCall(t.Call), ResultDigest: t.ResultDigest, ContentDigest: t.ContentDigest, Bytes: t.Bytes, Cached: t.Cached, Status: t.Status}
	})
}
