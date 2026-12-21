package orchestration

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// AccessState is where the trust steps of a shared worker's SSH access stand (IMPL-059 B6c).
type AccessState string

// The states of the SSH access: the host key is shown and waits for the administrator,
// the administrator confirmed it, the Orchestrator's first line is being written to the machine
// (it may stand there already, so the machine and its host key cannot change), the key is
// installed and verified on the machine, or the access was revoked.
const (
	AccessFingerprintPending   AccessState = "fingerprint_pending"
	AccessFingerprintConfirmed AccessState = "fingerprint_confirmed"
	AccessKeyInstalling        AccessState = "key_installing"
	AccessKeyInstalled         AccessState = "key_installed"
	AccessRevoked              AccessState = "revoked"
)

// Worker lifecycles stored in orchestrator.hosts.lifecycle. A deleting worker refuses
// enabling, enrollment and a new token while its machine is cleaned (R3).
const (
	LifecycleActive   = "active"
	LifecycleDeleting = "deleting"
)

// MaxSSHHostIDLength is the longest host id the installer on the machine accepts, so
// a worker created with SSH access is limited to it.
const MaxSSHHostIDLength = 32

// SSHCode is the only thing an SSH failure shows outside the adapter: a fixed, safe word.
// No message, address detail, banner or password ever travels with it.
type SSHCode string

// The safe codes of the SSH access (R15 and B6c-1).
const (
	// SSHUnreachable means the machine did not accept a connection (refused, no route, reset).
	SSHUnreachable SSHCode = "unreachable"
	// SSHTimeout means a connect or a command did not finish in time.
	SSHTimeout SSHCode = "timeout"
	// SSHAuthFailed means the password was refused; a ban by fail2ban looks the same.
	SSHAuthFailed SSHCode = "auth_failed"
	// SSHHostKeyChanged means the machine showed a host key other than the pinned one.
	SSHHostKeyChanged SSHCode = "host_key_changed"
	// SSHAddressRefused means the address is loopback, private or otherwise not allowed.
	SSHAddressRefused SSHCode = "address_refused"
	// SSHTargetRefused means the machine is not in a state the step may change (not root,
	// /root/.ssh owned by someone else or reached through a link).
	SSHTargetRefused SSHCode = "target_refused"
	// SSHBusy means another change holds the machine lock.
	SSHBusy SSHCode = "busy"
	// SSHFailed is any other failure of a step on the machine.
	SSHFailed SSHCode = "failed"
	// SSHBadArgs means the request itself is not valid.
	SSHBadArgs SSHCode = "bad_args"
	// SSHNeedsPassword means the key path is not open yet: the password step comes first.
	SSHNeedsPassword SSHCode = "needs_password"
	// SSHKeyRejected means the machine did not accept the Orchestrator's own key after it
	// was written (or still accepts it after it was removed).
	SSHKeyRejected SSHCode = "key_rejected"
	// SSHFingerprintMismatch means the key the machine showed is not the expected or the
	// confirmed fingerprint.
	SSHFingerprintMismatch SSHCode = "fingerprint_mismatch"
	// SSHSecretsUnavailable means ORCH_SECRETS_KEY is not configured, so no SSH step can
	// store or open a private key.
	SSHSecretsUnavailable SSHCode = "secrets_unavailable"
	// SSHBadState means the access is not in the state the step needs.
	SSHBadState SSHCode = "bad_state"
	// SSHReplacePending means a replacement key already waits beside the working one: it is
	// completed (verify, install) or cancelled before another replacement starts.
	SSHReplacePending SSHCode = "replace_pending"
	// SSHBundleUnavailable means the Orchestrator cannot build the preparation bundle: the
	// release files or the pinned CLIs it copies are missing or changed while being read.
	SSHBundleUnavailable SSHCode = "bundle_unavailable"
	// SSHPublicURLMissing means ORCH_PUBLIC_URL gives a remote worker no address to connect to: it
	// is not set, or it is not a [ValidPublicURL] (not https, a path, userinfo, a query, a
	// fragment, or the machine itself). No install or update starts.
	SSHPublicURLMissing SSHCode = "public_url_missing"
	// SSHNotDrained means an update was asked for a worker that is enabled or still holds
	// attempts or work sessions.
	SSHNotDrained SSHCode = "not_drained"
	// SSHEnrolledOtherKey means the worker is already connected with another machine key than
	// the one on the machine now.
	SSHEnrolledOtherKey SSHCode = "enrolled_other_key"
	// SSHUnitNotStopped means the install unit on the machine outlived its time limit and could not
	// be stopped: it may still be running, so the bundle directory it reads was left in place.
	SSHUnitNotStopped SSHCode = "unit_not_stopped"
)

// JobCodeWorkerInstalled is the code a job carries when it was cancelled after its last step: the
// program is installed (or updated) and running on the machine, and taking it off again is the
// uninstall job, not a cancel.
const JobCodeWorkerInstalled = "worker_installed"

// The steps of a preparation job, in the order the runner takes them. An update starts at
// [JobStepCheck]; an install has no check, no stop and, instead, a pair step. The start step also
// waits for the worker to register. An uninstall runs check, bundle, unit, then [JobStepKeyline], which
// removes the Orchestrator's own line from the machine and proves that its key no longer logs in, and
// [JobStepFinish], which completes the deletion of the worker (IMPL-059 B6c-2).
const (
	JobStepCheck   = "check"
	JobStepStop    = "stop"
	JobStepBundle  = "bundle"
	JobStepApt     = "apt"
	JobStepUnit    = "unit"
	JobStepPair    = "pair"
	JobStepStart   = "start"
	JobStepKeyline = "keyline"
	JobStepFinish  = "finish"
)

// SSHError is a failed SSH step. It carries a [SSHCode] and nothing else, so it is safe
// to log and to return to a caller.
type SSHError struct{ Code SSHCode }

// Error returns the safe code.
func (e *SSHError) Error() string { return "ssh " + string(e.Code) }

// NewSSHError builds the error of a code.
func NewSSHError(code SSHCode) error { return &SSHError{Code: code} }

// SSHCodeOf returns the SSH code carried by err, or false when err carries none.
func SSHCodeOf(err error) (SSHCode, bool) {
	if e, ok := errors.AsType[*SSHError](err); ok {
		return e.Code, true
	}
	return "", false
}

// ErrWorkerDeleting refuses a change of a worker that is being cleaned and deleted.
var ErrWorkerDeleting = errors.New("worker is being deleted")

// ErrWorkerHasAccess refuses a plain delete of a worker that has an SSH access: its
// machine was prepared by the Orchestrator and is cleaned by the uninstall job first.
var ErrWorkerHasAccess = errors.New("worker has ssh access; uninstall it first")

// ErrAccessJobActive refuses a second active job of a worker.
var ErrAccessJobActive = errors.New("worker already has an active job")

// ErrAccessJobStale refuses a write of a job by a runner whose lease or fence is no longer current.
var ErrAccessJobStale = errors.New("job lease or fence is stale")

// ErrAccessBusy refuses a change of an access whose operation lease another holder owns
// (an overlapping request or a job); it reaches the caller as the safe code busy.
var ErrAccessBusy = errors.New("worker access is busy")

// SealedSecret is a private key sealed under the keyring; it carries the id of the key
// that sealed it so a retained previous key can open it.
type SealedSecret struct {
	KeyID      string
	Nonce      []byte
	Ciphertext []byte
}

// KeySlot names which of the two keys of an access a reseal touches: the current key or the
// replacement that waits as pending.
type KeySlot string

// The two key slots of an access.
const (
	SlotCurrent KeySlot = "current"
	SlotPending KeySlot = "pending"
)

// PendingKey is a replacement key waiting beside the current access. It becomes the current
// key (generation Generation) only after it logged in and the old line left the machine.
type PendingKey struct {
	Sealed     SealedSecret
	PublicKey  string
	Generation int64
}

// AccessLease is the proof that its holder owns the operation lease of one access. Every
// change of the access or of the machine behind it is made under a lease; Generation is the
// generation of the access the holder read, so a stale holder's write is refused.
type AccessLease struct {
	HostID     string
	Token      string
	Generation int64
}

// SharedAccess is the stored SSH access of a shared worker. The sealed private key never
// leaves the store except through a cipher.
type SharedAccess struct {
	HostID              string
	Address             string
	Port                int
	HostKeyType         string
	HostKey             []byte
	Fingerprint         string
	ExpectedFingerprint string
	ConfirmedBy         string
	ConfirmedAt         time.Time
	Sealed              SealedSecret
	PublicKey           string
	State               AccessState
	// Generation is the generation of the current key; Pending is the replacement key, if any.
	Generation int64
	Pending    *PendingKey
	// LeaseHeld reports a live operation lease at the time of the read.
	LeaseHeld bool
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// KeyToInstall is the key the next install or verification works on: the pending
// replacement when there is one, the current key otherwise.
func (a SharedAccess) KeyToInstall() (sealed SealedSecret, publicKey string, slot KeySlot, generation int64) {
	if a.Pending != nil {
		return a.Pending.Sealed, a.Pending.PublicKey, SlotPending, a.Pending.Generation
	}
	return a.Sealed, a.PublicKey, SlotCurrent, a.Generation
}

// SharedAccessDraft is the access a store records: the host key the handshake showed and
// the worker's own key pair. Confirmed names the administrator when an expected
// fingerprint the handshake matched confirms the key at creation.
type SharedAccessDraft struct {
	HostID              string
	Address             string
	Port                int
	HostKeyType         string
	HostKey             []byte
	Fingerprint         string
	ExpectedFingerprint string
	Sealed              SealedSecret
	PublicKey           string
	CreatedBy           string
	ConfirmedBy         string
}

// Kinds and states of a preparation job (the runner is B6c-2).
const (
	JobInstall   = "install"
	JobUpdate    = "update"
	JobUninstall = "uninstall"

	JobQueued          = "queued"
	JobRunning         = "running"
	JobCancelRequested = "cancel_requested"
	JobSucceeded       = "succeeded"
	JobFailed          = "failed"
	JobCancelled       = "cancelled"
)

// AccessJob is one preparation, update or cleanup job of a worker. Fence rises at every
// claim, so a runner that lost its lease cannot write after a newer one took over.
type AccessJob struct {
	ID             string
	HostID         string
	Kind           string
	State          string
	Step           string
	ErrorCode      string
	Fence          int64
	LeaseOwner     string
	LeaseUntil     time.Time
	CreatedBy      string
	ReleaseSHA     string
	BundleSumsHash string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	FinishedAt     time.Time
}

// Active reports whether the job has not finished.
func (j AccessJob) Active() bool {
	return j.State == JobQueued || j.State == JobRunning || j.State == JobCancelRequested
}

// ValidJobKind reports whether kind names a job the runner knows.
func ValidJobKind(kind string) bool {
	return kind == JobInstall || kind == JobUpdate || kind == JobUninstall
}

var sshHostIDPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// ValidSSHHostID admits the host ids an SSH worker may have: at most 32 characters of
// [a-z0-9_-], the limit of the installer on the machine.
func ValidSSHHostID(id string) bool { return sshHostIDPattern.MatchString(id) }

// AccessMarker is the comment that marks the line the Orchestrator owns in the
// authorized_keys file of a worker's machine.
func AccessMarker(hostID string) string { return "breans-worker-" + hostID }

// AuthorizedKeyLine builds the authorized_keys line of the Orchestrator's own key for a
// worker: restricted, and limited to the outgoing address of the Orchestrator when
// source is set. publicKey is the "ssh-ed25519 AAAA…" form.
func AuthorizedKeyLine(publicKey, source, hostID string) string {
	options := "restrict"
	if source != "" {
		options = `from="` + source + `",restrict`
	}
	return options + " " + strings.TrimSpace(publicKey) + " " + AccessMarker(hostID)
}

var sshNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// ValidSSHAddress admits a DNS name or an IP literal without a zone, scheme, path or
// port. Whether the address is allowed is decided at connect time on the real peer.
func ValidSSHAddress(address string) bool {
	if address == "" || len(address) > 253 {
		return false
	}
	if ip, err := netip.ParseAddr(address); err == nil {
		return ip.Zone() == ""
	}
	return sshNamePattern.MatchString(address)
}

// ValidSSHPort reports whether port is a TCP port.
func ValidSSHPort(port int) bool { return port >= 1 && port <= 65535 }

var publicURLHostPattern = regexp.MustCompile(`^[A-Za-z0-9.:-]+$`)

// ValidPublicURL reports whether raw is an address a remote worker may be told to connect to: the
// rule of the installer on the machine (provision.sh, check_orch_url). It is an absolute https base
// URL with a host, a port that is not 0, and no path (a single "/" is allowed), userinfo, query or
// fragment; the host is not the machine itself (loopback, an unspecified address, localhost).
func ValidPublicURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "?#@") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	host := u.Hostname()
	if host == "" || !publicURLHostPattern.MatchString(host) {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || !ValidSSHPort(n) {
			return false
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return !ip.IsLoopback() && !ip.IsUnspecified()
	}
	lower := strings.ToLower(host)
	return lower != "localhost" && !strings.HasSuffix(lower, ".localhost")
}

var fingerprintPattern = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// NormalizeFingerprint accepts a fingerprint as ssh-keygen -lf shows it ("SHA256:…") and
// returns it trimmed, or false when it is not one.
func NormalizeFingerprint(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, fingerprintPattern.MatchString(s)
}
