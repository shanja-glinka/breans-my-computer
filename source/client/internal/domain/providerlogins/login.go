package providerlogins

import "regexp"

// MaxLogins is the most logins one executor may hold on a personal computer, the default login included.
const MaxLogins = 8

// MaxLabelLength is the longest label a login may have.
const MaxLabelLength = 64

var (
	labelPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	idPattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// ValidLabel reports whether label is a login label: one to 64 letters, digits, dots, underscores or hyphens. A label is what
// the owner sees for a login, so it never carries a path.
func ValidLabel(label string) bool {
	return labelPattern.MatchString(label)
}

// ValidID reports whether id is a login ID: 32 lowercase hexadecimal digits, which the host draws at random and never derives
// from a path.
func ValidID(id string) bool {
	return idPattern.MatchString(id)
}

// Kind is how a login starts its program.
type Kind string

const (
	// KindDefault is the command the program uses now, with the environment it has now.
	KindDefault Kind = "default"
	// KindCommand is a wrapper command such as claude-work, which chooses its login from the name it is invoked by.
	KindCommand Kind = "command"
	// KindFolder is the program with its configuration folder set to a folder the owner chose.
	KindFolder Kind = "folder"
)

// Valid reports whether k is one of the three login kinds.
func (k Kind) Valid() bool {
	switch k {
	case KindDefault, KindCommand, KindFolder:
		return true
	}
	return false
}

// Binding is what a login runs: the path it was invoked by, the file that path resolved to, the SHA-256 of that file and the
// version line the program printed for it. A change of any of them makes the login need the owner's confirmation.
type Binding struct {
	InvokedPath    string
	ResolvedTarget string
	SHA256         string
	VersionLine    string
}

// Login is one provider login of an executor on a personal computer. Its position in the registry is its priority. Generation
// rises when the owner confirms a changed binding, and health recorded under another generation does not apply to it.
type Login struct {
	ID         string
	Executor   string
	Kind       Kind
	Label      string
	Binding    Binding
	Generation int64
	Enabled    bool
}
