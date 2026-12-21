package conversation

// CommissionOwnerWatch binds a standing timed check to the exact instruction
// and personal role that the owner authorized.
type CommissionOwnerWatch struct {
	SourceMessageID string
	SourceRevision  int64
	RoleGeneration  int64
}
