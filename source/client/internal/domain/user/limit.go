package user

// The reasons of a refusal for a size limit. They are a closed list the clients read (the extension reason of the GraphQL
// error, listed in the schema description of the mutations that refuse them); the text of a refusal is not the reason.
const (
	// LimitStateTooLarge reports that the encoded state of a pool draft is larger than its bound (path "state").
	LimitStateTooLarge = "state_too_large"
	// LimitMembersTooMany reports more agents than a draft or a pool list holds.
	LimitMembersTooMany = "members_too_many"
	// LimitRolesTooMany reports more roles on one member of a draft.
	LimitRolesTooMany = "roles_too_many"
	// LimitSkillsTooMany reports more skills on one role of a draft.
	LimitSkillsTooMany = "skills_too_many"
	// LimitKeyTooLong reports a role key (or a default role key) longer than its bound in bytes.
	LimitKeyTooLong = "key_too_long"
	// LimitSkillRefTooLong reports a skill of a role longer than its bound in bytes.
	LimitSkillRefTooLong = "skill_ref_too_long"
	// LimitNameTooLong reports a name longer than its bound: in bytes for the raw name of a draft, in runes for the name
	// of a pool at its creation (after its spaces are trimmed).
	LimitNameTooLong = "name_too_long"
)

// LimitError is a [ValidationError] of a size limit: the value at Path is longer or holds more items than Limit allows.
// Reason is one of the Limit codes above. Its message is the message of the ValidationError it wraps, so the text of a
// refusal is what it was before the reason existed, and errors.As for a [ValidationError] still finds it.
type LimitError struct {
	Reason string
	Path   string
	Limit  int
	Err    *ValidationError
}

// NewLimitError builds the refusal of the size limit at path: the reason, the bound, and the validation text.
func NewLimitError(reason, path string, limit int, text string) *LimitError {
	return &LimitError{Reason: reason, Path: path, Limit: limit, Err: &ValidationError{Field: path, Reason: text}}
}

// Error returns the message of the validation it wraps.
func (e *LimitError) Error() string { return e.Err.Error() }

// Unwrap returns the validation it wraps.
func (e *LimitError) Unwrap() error { return e.Err }

// At returns the same refusal at another path, the position the client shows; the message keeps the field it had.
func (e *LimitError) At(path string) *LimitError {
	out := *e
	out.Path = path
	return &out
}
