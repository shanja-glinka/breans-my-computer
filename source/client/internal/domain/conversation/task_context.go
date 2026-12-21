package conversation

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	pc "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerconnection"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// TaskSource records the exact archived message bytes admitted to one task.
// Ordinary edits retain this accepted revision; redaction invalidates it.
type TaskSource struct {
	MessageID   string
	Revision    int64
	Digest      string
	Position    int64
	ReplyParent bool
	Files       []TaskFile
}

// TaskFile is a safe confirmed attachment descriptor, not a fetch capability.
type TaskFile struct {
	MediaID, BindingKey, Name, MIME, Kind string
	Ordinal                               int
	Size                                  int64
}

// LoopParent is the same trusted provenance frozen in the Chat payload and the helper's task context.
type LoopParent = orchv1.LoopParent

// TaskContext freezes the full payload in Messenger, while its non-body passport
// is the only source metadata stored by Core. Authority is filled once after
// funding resolution and reused without regenerating prompts or deadlines.
type TaskContext struct {
	Kind         string `json:",omitempty"`
	Passport     pc.MessengerOriginPassport
	Sources      []TaskSource
	ToolSources  []TaskSource            `json:",omitempty"`
	ToolScope    *contextstate.ToolScope `json:",omitempty"`
	PersonalRole *PersonalRoleSnapshot   `json:",omitempty"`
	Payload      []byte
	Spec         []byte
	Authority    *pc.RouteRequest
	// SessionEpoch is the member's session epoch captured together with the
	// behaviour version at preparation (IMPL-059 B3b): "<captured version>.<the
	// member's worker epoch then>". The task is submitted with it and never with
	// the member's present epoch, so a submission repeated after a lost response
	// or a restart carries the same bytes. Empty for a task created without a
	// session key.
	SessionEpoch string `json:",omitempty"`
	// LoopParent is set only on a helper run that an assistant turn started; it is omitted otherwise, so existing digests stay the same.
	LoopParent *LoopParent `json:",omitempty"`
}

// Validate checks that the saved payload is exactly the admitted byte sequence.
func (c TaskContext) Validate() error {
	return c.validate(taskContextLive)
}

// ValidateForHistoricalPassport checks stored evidence without re-resolving an
// older selected effort through the runtime catalogue's current defaults.
func (c TaskContext) ValidateForHistoricalPassport() error {
	return c.validate(taskContextHistorical)
}

// ValidateForLegacyRuntimeReauthorization validates an accepted task whose
// stored Core authority predates runtime claims. It is only a migration
// predicate; callers must obtain fresh Core authority before any new send.
func (c TaskContext) ValidateForLegacyRuntimeReauthorization() error {
	if c.Authority == nil || c.Authority.Runtime != nil || c.validate(taskContextLegacyRuntime) != nil {
		return pc.ErrInvalid
	}
	return nil
}

type taskContextValidation uint8

const (
	taskContextLive taskContextValidation = iota
	taskContextHistorical
	taskContextLegacyRuntime
)

func (c TaskContext) validate(mode taskContextValidation) error {
	if c.Kind != "" && c.Kind != producttools.MainInputKind || c.Kind == producttools.MainInputKind && (c.Authority != nil || c.ToolScope == nil) {
		return pc.ErrInvalid
	}
	if c.SessionEpoch != "" && !strings.HasPrefix(c.SessionEpoch, strconv.FormatInt(c.Passport.BehaviorVersion, 10)+".") {
		// The epoch names the version the task executes: a captured epoch of
		// another version would reset a session under the wrong executor.
		return pc.ErrInvalid
	}
	if c.Passport.Validate() != nil || !json.Valid(c.Spec) || c.ManifestDigest() != c.Passport.Context.ManifestDigest || !json.Valid(c.Payload) || len(c.Payload) == 0 ||
		int64(len(c.Payload)) != c.Passport.Context.InputBytes || contextstate.Digest(c.Payload) != c.Passport.PayloadDigest || len(c.Sources) == 0 {
		return pc.ErrInvalid
	}
	if !c.validLoopParent() {
		return pc.ErrInvalid
	}
	if c.ToolScope != nil && (c.ToolScope.Policy != contextstate.ProductReadTools || len(c.ToolScope.Resources) > contextstate.ToolScopeLimit || len(c.ToolSources) != len(c.ToolScope.Resources)) {
		return pc.ErrInvalid
	}
	if c.PersonalRole != nil && (c.Passport.ConversationID == "" || c.PersonalRole.BindingGeneration < 1 || c.PersonalRole.Validate() != nil) {
		return pc.ErrInvalid
	}
	trigger := false
	for _, s := range c.Sources {
		if s.MessageID == "" || s.Revision < 1 || s.Digest == "" || s.Position < 1 {
			return pc.ErrInvalid
		}
		if s.MessageID == c.Passport.SourceMessageID {
			trigger = s.Revision == c.Passport.SourceRevision && s.Digest == c.Passport.SourceDigest && s.Position == c.Passport.CutoffPosition
		}
	}
	if !trigger {
		return pc.ErrInvalid
	}
	if a := c.Authority; a != nil {
		p := c.Passport
		if a.Validate() != nil || len(a.AllowedRoutes) == 0 || a.Origin != "messenger" || a.WorkClass != pc.WorkTask || a.IntentID != p.TaskID || a.ContainerID != p.ConversationID || a.RequesterID != p.RequesterID || a.SubjectID != p.RequesterID || a.BudgetOwnerID != p.PayerID || a.AgentID != p.AgentID || a.BehaviorVersion != p.BehaviorVersion || a.Executor != p.Executor || a.ContextRevisionID != p.Context.RevisionID || a.ContextManifestDigest != p.Context.ManifestDigest || a.VisibilityEpoch != p.PolicyEpoch || a.Bounds.DurationMS < p.DurationMS || a.Bounds.MaxInputBytes < p.Context.InputBytes {
			return pc.ErrInvalid
		}
		switch {
		case a.Runtime == nil:
			// Historical readers may retain the requested runtime, but a live
			// task can use this legacy shape only as input to a fresh Core
			// resolution. The old authority's model was the selected pin.
			if mode == taskContextLive || a.Model != p.Model {
				return pc.ErrInvalid
			}
		case a.ValidateRuntimeAuthority() != nil || a.Runtime.Executor != p.Executor || a.Model != a.Runtime.Model:
			return pc.ErrInvalid
		case a.Runtime.ResolutionReason == pc.RuntimeResolutionPlatformDefault:
			if a.FundingPlanID != pc.PlatformPlanID || a.Runtime.PersonalRuntimeAuthorized || a.PersonalHostID != "" ||
				(mode == taskContextHistorical && a.Runtime.Model == p.Model && (p.Effort == "" || a.Runtime.Effort == p.Effort)) ||
				(mode != taskContextHistorical && !pc.RuntimeResolutionMatchesRequest(p.Executor, p.Model, p.Effort, a.Runtime.Model, a.Runtime.Effort, a.Runtime.ResolutionReason)) {
				return pc.ErrInvalid
			}
		default:
			if a.Runtime.ResolutionReason != "" {
				return pc.ErrInvalid
			}
			if mode == taskContextHistorical {
				if a.Model != p.Model || a.Runtime.Model != p.Model || (p.Effort != "" && a.Runtime.Effort != p.Effort) {
					return pc.ErrInvalid
				}
			} else if mode == taskContextLive && !pc.RuntimeResolutionMatchesRequest(p.Executor, p.Model, p.Effort, a.Runtime.Model, a.Runtime.Effort, "") {
				return pc.ErrInvalid
			}
		}
		for _, route := range a.AllowedRoutes {
			if a.ValidateSelection(route) != nil {
				return pc.ErrInvalid
			}
		}
	}
	return nil
}

func (c TaskContext) validLoopParent() bool {
	var markers struct {
		LoopParent           json.RawMessage `json:"loopParent"`
		NoSessionPersistence json.RawMessage `json:"noSessionPersistence"`
	}
	if err := json.Unmarshal(c.Payload, &markers); err != nil {
		// Non-object payloads were byte-checked above and cannot carry helper markers.
		return c.LoopParent == nil
	}
	if markers.LoopParent == nil && markers.NoSessionPersistence == nil {
		return c.LoopParent == nil
	}
	var payload struct {
		LoopParent           *LoopParent
		NoSessionPersistence bool
	}
	if c.LoopParent == nil || markers.LoopParent == nil || markers.NoSessionPersistence == nil ||
		json.Unmarshal(markers.LoopParent, &payload.LoopParent) != nil ||
		json.Unmarshal(markers.NoSessionPersistence, &payload.NoSessionPersistence) != nil {
		return false
	}
	return payload.NoSessionPersistence && payload.LoopParent != nil && *payload.LoopParent == *c.LoopParent &&
		c.LoopParent.Valid() && c.LoopParent.TaskID != c.Passport.TaskID && c.Passport.ConversationID != "" && c.SessionEpoch == "" && c.Kind == ""
}

// ManifestDigest binds immutable submitted spec bytes to stable source IDs,
// archival revisions and safe confirmed file descriptors.
func (c TaskContext) ManifestDigest() string {
	b, _ := json.Marshal(struct {
		SpecDigest   string
		Sources      []TaskSource
		ToolSources  []TaskSource            `json:",omitempty"`
		ToolScope    *contextstate.ToolScope `json:",omitempty"`
		Kind         string                  `json:",omitempty"`
		PersonalRole *PersonalRoleSnapshot   `json:",omitempty"`
		LoopParent   *LoopParent             `json:",omitempty"`
	}{contextstate.Digest(c.Spec), c.Sources, c.ToolSources, c.ToolScope, c.Kind, c.PersonalRole, c.LoopParent})
	return contextstate.Digest(b)
}
