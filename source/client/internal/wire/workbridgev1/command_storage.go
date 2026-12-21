package workbridgev1

import (
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// storedWorkCommand pins the negotiated kind alongside the command's exact
// argument bytes. The bytes are encoded as a string so JSONB cannot reorder
// the arguments covered by DispatchDigest.
type storedWorkCommand struct {
	Version              int              `json:"_workCommand"`
	Args                 []byte           `json:"argumentBytes"`
	WorkInput            *WorkInput       `json:"workInput,omitempty"`
	PublicationRejection *RejectedReceipt `json:"publicationRejection,omitempty"`
	PublicationVisible   *VisibleReceipt  `json:"publicationVisible,omitempty"`
}

// StoreTypedArgs produces the durable argument column for a typed delivery.
func (c Command) StoreTypedArgs() ([]byte, error) {
	if !c.RequiresTypedAck() || c.validateWorkDelivery() != nil {
		return nil, workleasev1.ErrInvalid
	}
	return json.Marshal(storedWorkCommand{WorkCommandVersion, c.Args, c.WorkInput, c.PublicationRejection, c.PublicationVisible})
}

// RequiresTypedAck reports whether the stored command's mode requires
// an acknowledgement of its exact input or publication outcome.
func (c Command) RequiresTypedAck() bool {
	return c.WorkInput != nil || c.PublicationRejection != nil || c.PublicationVisible != nil ||
		c.Op == WorkInputGapOp || c.Op == WorkPublicationRejectedOp || c.Op == WorkPublicationVisibleOp
}

// RestoreStoredArgs reads the persisted command mode and reconstructs its
// arguments. The command ID, Work ID and operation come from the locked row.
func (c *Command) RestoreStoredArgs(raw []byte) error {
	if len(raw) == 0 && !c.RequiresTypedAck() {
		c.Args = nil
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if _, typed := fields["_workCommand"]; !typed {
		if c.RequiresTypedAck() {
			return workleasev1.ErrInvalid
		}
		c.Args = raw
		return nil
	}
	var saved storedWorkCommand
	if workleasev1.StrictJSON(raw, &saved) != nil || saved.Version != WorkCommandVersion {
		return workleasev1.ErrInvalid
	}
	c.Args, c.WorkInput, c.PublicationRejection, c.PublicationVisible = saved.Args, saved.WorkInput, saved.PublicationRejection, saved.PublicationVisible
	if !c.RequiresTypedAck() {
		return workleasev1.ErrInvalid
	}
	return c.validateWorkDelivery()
}

// MatchesStoredScope checks that a stored typed delivery belongs to the
// authenticated owner and locked binding's container.
func (c Command) MatchesStoredScope(ownerID, containerID string) bool {
	if c.WorkInput != nil {
		return c.WorkInput.Scope.OwnerID == ownerID && c.WorkInput.Scope.ContainerID == containerID
	}
	if c.PublicationVisible != nil {
		return c.PublicationVisible.ContainerID == containerID
	}
	return c.PublicationRejection == nil || c.PublicationRejection.ContainerID == containerID
}
