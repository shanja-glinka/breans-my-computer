package orchestration

// ErrorKind classifies a failed turn of a provider by the cause the host acts on. The zero value is no kind: an ordinary
// failure, a failure the server retries itself, or a word the adapter does not know.
type ErrorKind string

// Kinds of [ErrorKind].
const (
	// ErrorKindRateLimit is the kind of a turn the provider refused because the limit of the login is used up.
	ErrorKindRateLimit ErrorKind = "rate_limit"
	// ErrorKindAuthLost is the kind of a turn the provider refused because it no longer accepts the login: the login is
	// revoked, signed out, on hold, or must be verified again.
	ErrorKindAuthLost ErrorKind = "auth_lost"
	// ErrorKindBilling is the kind of a turn the provider refused because of the billing of the login.
	ErrorKindBilling ErrorKind = "billing"
	// ErrorKindProviderNetwork is the kind of a turn that could not reach the provider and that the server did not retry.
	ErrorKindProviderNetwork ErrorKind = "provider_network"
	// ErrorKindProgramEnded is the kind of a turn whose program ended by itself under it, so no answer of the provider names the cause.
	ErrorKindProgramEnded ErrorKind = "program_ended"
)

// ProviderFailure reports a failed turn whose cause the adapter of the provider CLI recognized from a structured event of the
// provider, and names it by Kind. Err is the failure itself, kept for the operator log; the safe class of the CLI is still
// reached through Unwrap.
type ProviderFailure struct {
	Kind ErrorKind
	Err  error
}

// Error returns the kind of the failure first, then the failure of the CLI.
func (e *ProviderFailure) Error() string {
	if e.Err == nil {
		return "provider failure " + string(e.Kind)
	}
	return "provider failure " + string(e.Kind) + ": " + e.Err.Error()
}

// Unwrap returns the failure of the CLI.
func (e *ProviderFailure) Unwrap() error { return e.Err }
