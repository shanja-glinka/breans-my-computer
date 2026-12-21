package conversation

import "time"

// PersonalRoleSnapshotVersion is the Messenger projection of the authenticated
// agentsv1 personal-role snapshot contract. The Core machine envelope carries
// the transport version; this value is persisted with each frozen task.
const PersonalRoleSnapshotVersion = 1

const (
	personalRoleMaxCapabilities = 64 // workbridgev1.MaxCapabilities
	personalRoleMaxTools        = 16 // workrole.MaxTools: role and pinned-skill tools together
	personalRoleMaxSkills       = 8  // workrole.MaxSkills, migration 00106
	personalRoleMaxChecks       = 5  // workrole.MaxChecks, migration 00098
)

// PersonalRoleRevision is Messenger's typed projection of one immutable Core
// role revision. It carries prompt material and private commands only in the
// authenticated Core-to-Messenger snapshot and the frozen task context.
type PersonalRoleRevision struct {
	ID           string              `json:"id"`
	RoleID       string              `json:"roleId"`
	Key          string              `json:"key"`
	Name         string              `json:"name"`
	Revision     int64               `json:"revision"`
	Instructions string              `json:"instructions"`
	Workspace    string              `json:"workspace"`
	Capabilities []string            `json:"capabilities"`
	Tools        []PersonalRoleTool  `json:"tools"`
	Checks       []PersonalRoleCheck `json:"checks"`
	Skills       []PersonalRoleSkill `json:"skills"`
	Description  string              `json:"description"`
	Digest       string              `json:"digest"`
	CreatedAt    time.Time           `json:"createdAt"`
}

// Validate checks the snapshot's identity, required content, and storage-backed
// list bounds. Core owns role semantics and validates the revision before it
// crosses the authenticated machine boundary.
func (r PersonalRoleRevision) Validate() error {
	if r.ID == "" || r.RoleID == "" || r.Key == "" || r.Name == "" || r.Revision < 1 || r.Instructions == "" || r.Workspace == "" || r.Digest == "" ||
		len(r.Capabilities) > personalRoleMaxCapabilities || len(r.Tools) > personalRoleMaxTools || len(r.Skills) > personalRoleMaxSkills || len(r.Checks) > personalRoleMaxChecks {
		return ErrInvalidPersonalRoleSnapshot
	}
	toolCount := len(r.Tools)
	for _, tool := range r.Tools {
		if !personalRoleToolShapeValid(tool) {
			return ErrInvalidPersonalRoleSnapshot
		}
	}
	for _, skill := range r.Skills {
		if skill.SkillID == "" || skill.RevisionID == "" || skill.Key == "" || skill.Revision < 1 || skill.Name == "" || skill.Description == "" || skill.Body == "" || skill.Digest == "" {
			return ErrInvalidPersonalRoleSnapshot
		}
		toolCount += len(skill.Tools)
		for _, tool := range skill.Tools {
			if !personalRoleToolShapeValid(tool) {
				return ErrInvalidPersonalRoleSnapshot
			}
		}
	}
	for _, check := range r.Checks {
		if check.Situation == "" || check.Temptation == "" || check.Expected == "" {
			return ErrInvalidPersonalRoleSnapshot
		}
	}
	if toolCount > personalRoleMaxTools {
		return ErrInvalidPersonalRoleSnapshot
	}
	return nil
}

// PersonalRoleTool is a tool descriptor embedded in a frozen role revision.
type PersonalRoleTool struct {
	Name               string                     `json:"name"`
	Purpose            string                     `json:"purpose"`
	WhenToUse          string                     `json:"whenToUse"`
	Command            string                     `json:"command"`
	Arguments          []PersonalRoleToolArgument `json:"arguments"`
	ChangesState       bool                       `json:"changesState"`
	ChecksResult       bool                       `json:"checksResult,omitempty"`
	ChecksBatch        bool                       `json:"checksBatch,omitempty"`
	ImageOutputVersion int                        `json:"imageOutputVersion,omitempty"`
}

// PersonalRoleToolArgument is one typed argument in a private role tool.
type PersonalRoleToolArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// PersonalRoleCheck is one scenario in a frozen role revision.
type PersonalRoleCheck struct {
	Situation  string `json:"situation"`
	Temptation string `json:"temptation"`
	Expected   string `json:"expected"`
}

// PersonalRoleSkill is one immutable skill revision embedded in a role.
type PersonalRoleSkill struct {
	SkillID     string             `json:"skillId"`
	RevisionID  string             `json:"revisionId"`
	Key         string             `json:"key"`
	Revision    int64              `json:"revision"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Body        string             `json:"body"`
	Tools       []PersonalRoleTool `json:"tools,omitempty"`
	Digest      string             `json:"digest"`
}

// PersonalRoleSnapshot is the authenticated role response and its task-frozen
// form. BindingGeneration is zero on a fresh Core read and set before task save.
type PersonalRoleSnapshot struct {
	SnapshotVersion   int                  `json:"snapshotVersion"`
	BindingGeneration int64                `json:"bindingGeneration,omitempty"`
	Role              PersonalRoleRevision `json:"role"`
}

// Validate checks the typed role snapshot version and its bounded revision.
func (s PersonalRoleSnapshot) Validate() error {
	if s.SnapshotVersion != PersonalRoleSnapshotVersion {
		return ErrInvalidPersonalRoleSnapshot
	}
	return s.Role.Validate()
}

func personalRoleToolShapeValid(tool PersonalRoleTool) bool {
	if tool.Name == "" || tool.Purpose == "" || tool.WhenToUse == "" || tool.Command == "" || len(tool.Arguments) > 16 ||
		tool.ImageOutputVersion < 0 || tool.ImageOutputVersion > 1 || (tool.ImageOutputVersion != 0 && (tool.ChecksResult || tool.ChecksBatch)) {
		return false
	}
	for _, argument := range tool.Arguments {
		if argument.Name == "" || argument.Description == "" {
			return false
		}
	}
	return true
}
