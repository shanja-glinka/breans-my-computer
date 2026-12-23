package workbridgev1

// WorkTextKind selects the published representation and visibility rules. The publication receipts of the Work bridge carry it, so
// the type lives in this package; workconvv1 keeps aliases (IMPL-083 phase 4 P3).
type WorkTextKind string

const (
	// WorkFinal is a final message of the representative.
	WorkFinal WorkTextKind = "final"
	// WorkProgress is one ordinary progress message.
	WorkProgress WorkTextKind = "progress"
	// WorkQuestion is an input request to the owner.
	WorkQuestion WorkTextKind = "question"
	// WorkForm is a question with a structured form.
	WorkForm WorkTextKind = "form"
	// WorkNotice is a finding published by an assignment cycle.
	WorkNotice WorkTextKind = "assignment_notice"
)

// Valid reports whether k is one of the published kinds.
func (k WorkTextKind) Valid() bool {
	switch k {
	case WorkFinal, WorkProgress, WorkQuestion, WorkForm, WorkNotice:
		return true
	}
	return false
}
