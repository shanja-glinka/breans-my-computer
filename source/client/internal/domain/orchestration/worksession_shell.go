package orchestration

import (
	"errors"
	"fmt"
	"time"
)

// Kinds of a work session. A shell is the read-only terminal of a work (IMPL-071 З5).
const (
	WorkKindAgent = "agent"
	WorkKindShell = "shell"
	// WorkKindComputer is the owner's terminal in the computer home.
	WorkKindComputer = "computer"
)

// WorkReasonRevoked is the reason of a shell the work's binding left: the work was bound to another computer or generation.
const WorkReasonRevoked = "revoked"

// MaxWorkShellsPerHost bounds the live shells of one computer.
const MaxWorkShellsPerHost = 2

// ErrWorkShellRevoked refuses attach and input to a terminal whose work no longer has the binding it was opened for.
var ErrWorkShellRevoked = fmt.Errorf("work shell revoked: %w", ErrWorkSessionState)

// ErrWorkShellUnsupported refuses an open on a computer that does not announce work_shell_v1 for its Codex CLI.
var ErrWorkShellUnsupported = errors.New("work shell not supported by the computer")

// IsShell reports whether the session is the read-only terminal of a work.
func (s WorkSession) IsShell() bool { return s.Kind == WorkKindShell || s.Kind == WorkKindComputer }

// Revoked reports whether the session was closed because its work no longer has the binding it was opened for.
func (s WorkSession) Revoked() bool { return s.IsShell() && s.Reason == WorkReasonRevoked }

// WorkShellOpen asks to open the terminal of a work on the computer Core binds it to. The binding is Core's, never the
// conversation's. Key is the new opaque tmux key; the caller generates it.
type WorkShellOpen struct {
	// Kind is computer for the owner's home terminal; empty means the existing work shell.
	Kind           string `json:"kind,omitempty"`
	Actor          WorkSessionActor
	RequestKey     string
	ConversationID string
	WorkID         string
	// ContainerID is Core's container of the work: the computer resolves the folder by it. WorkID stays the key of authorization and
	// of the single live terminal of the owner's work.
	ContainerID       string
	HostID            string
	BindingGeneration int64
	FolderGeneration  int64
	Key               string
	SeenWithin        time.Duration
	CommandTTL        time.Duration
}

// Validate checks the shape of the request.
func (o WorkShellOpen) Validate() error {
	if o.Kind == WorkKindComputer {
		if o.Actor.ID == "" || o.RequestKey == "" || o.ConversationID == "" || o.HostID == "" || !ValidWorkKey(o.Key) || o.WorkID != "" || o.ContainerID != "" || o.BindingGeneration != 0 || o.FolderGeneration != 0 {
			return ErrInvalid
		}
		return nil
	}
	if o.Kind != "" && o.Kind != WorkKindShell {
		return ErrInvalid
	}
	if o.Actor.ID == "" || o.RequestKey == "" || o.ConversationID == "" || o.WorkID == "" || o.ContainerID == "" || o.HostID == "" || !ValidWorkKey(o.Key) ||
		o.BindingGeneration < 0 || o.FolderGeneration < 0 {
		return ErrInvalid
	}
	return nil
}

// WorkShellSync is the current binding of a work as Core holds it; an empty HostID is a work without a computer.
type WorkShellSync struct {
	Actor             WorkSessionActor
	WorkID            string
	HostID            string
	BindingGeneration int64
	CommandTTL        time.Duration
}
