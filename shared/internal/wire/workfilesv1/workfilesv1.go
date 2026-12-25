// Package workfilesv1 defines the two streaming routes that move the bytes of the files of a Work between the owner's
// computer and Core (IMPL-071 P7, stage 3): GET reads the bytes of an inbound file the computer has to fetch and of an
// outbound file Core already stores, PUT uploads the bytes of an announced outbound file. The computer calls them as its own
// host over the Orchestrator host route; the Orchestrator verifies the host, adds the authority it built from the verified
// personal worker (owner, host, generation) and calls the Core route. The authority is carried in the query of the Core
// route, which the machine assertion of the call signs together with the path, and a body never names an owner or a host.
package workfilesv1

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Routes of the stream. The file id is the last path segment.
const (
	// CorePathPrefix starts the path of a file on the Core route (Orchestrator → Core); an id follows.
	CorePathPrefix = wire.MachinePathPrefix + "work:files/"
	// HostPathFormat is the path of a file on the host route (computer → Orchestrator), formatted with the host id and the file id.
	HostPathFormat = wire.MachinePathPrefix + "hosts/%s/work:files/%s"
	// RouteClass is the route class of the machine assertion of both routes.
	RouteClass = "work-files"
)

// MaxFileBytes is the largest file the routes carry: 25 MiB, the limit of a file of a Work (domain/workfile.MaxFileBytes, which a
// test keeps equal). The computer and the Orchestrator read it from here because they talk to Core through the wire alone.
const MaxFileBytes int64 = 25 << 20

// ValidFileID reports whether id is the form every file id takes: a lower-case uuid (8-4-4-4-12 hex digits). A client checks it
// before the id goes into a path.
func ValidFileID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range id {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// Names of the query parameters of the authority on the Core route.
const (
	// QueryOwner is the owner of the work the verified personal worker belongs to.
	QueryOwner = "owner"
	// QueryHost is the host that signed the request.
	QueryHost = "host"
	// QueryGeneration is the generation of the personal worker at that time.
	QueryGeneration = "gen"
	// QueryHostGeneration is the registration generation the sending process of the computer holds, on the computer's file call to the
	// Orchestrator. The signature covers it; a call without it, or with an older one, is refused with the stale fence (IMPL-084 phase 4-O4 C3).
	QueryHostGeneration = "hostGeneration"
)

// Headers of the bytes. The announced facts are in the answer of a GET so the computer checks what it received.
const (
	// HeaderSHA256 carries the sha256 (64 lower-case hex digits) of the body of a GET answer.
	HeaderSHA256 = "X-Work-File-Sha256"
	// HeaderName carries the sanitized name of the file in a GET answer (percent-encoded).
	HeaderName = "X-Work-File-Name"
	// HeaderKeptPath carries, on the report of a failed outbound file, the place of the copy the computer kept (percent-encoded,
	// D-221 item 5): Core shows it to the owner of the work alone and never reads it. It is a header because access logs hold the
	// query of a request, and a place on the owner's computer goes into no log.
	HeaderKeptPath = "X-Work-File-Kept"
)

// CapabilityWorkFilesV1 is announced by an owner's computer that stores the files of a Work and moves them over these routes.
// It is a marker of the host, no capability a role or a grant can name. Core uses it only from stage 4 on: a computer
// without it gets no message with files.
const CapabilityWorkFilesV1 = "work_files_v1"

// MaxKeptPathBytes bounds the place a computer names for a kept copy.
const MaxKeptPathBytes = 1024

// ValidKeptPath reports whether p is an absolute path of a system, of bounded valid text without control characters; empty is no
// place and is valid.
func ValidKeptPath(p string) bool {
	if p == "" {
		return true
	}
	absolute := p[0] == '/' || len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	return absolute && len(p) <= MaxKeptPathBytes && utf8.ValidString(p) && strings.IndexFunc(p, unicode.IsControl) < 0
}

// SetKeptPath names the kept copy p in the headers of a report; an empty p names none.
func SetKeptPath(h http.Header, p string) {
	if p != "" {
		h.Set(HeaderKeptPath, url.PathEscape(p))
	}
}

// KeptPathOf reads the kept copy a report names, empty for none; ok is false when the header holds no valid place.
func KeptPathOf(h http.Header) (p string, ok bool) {
	p, err := url.PathUnescape(h.Get(HeaderKeptPath))
	if err != nil || !ValidKeptPath(p) {
		return "", false
	}
	return p, true
}

// Refusals of the routes. A code names its cause so the computer knows whether to repeat, give up or report.
const (
	// CodeNotYet answers a PUT for a file no announcement reached yet: the computer repeats later.
	CodeNotYet wire.Code = "work_file_not_yet"
	// CodeConflict answers an upload that disagrees with the stored file: another sha256 for a stored file, a failed file.
	CodeConflict wire.Code = "work_file_conflict"
	// CodeMismatch answers bytes whose size or sha256 differ from the announced ones; the row is never changed.
	CodeMismatch wire.Code = "work_file_mismatch"
	// CodeTooLarge answers a body larger than the 25 MiB a file may have.
	CodeTooLarge wire.Code = "work_file_too_large"
	// CodeLimit answers a file, a text, a work or an owner over its limit; the message names the scope.
	CodeLimit wire.Code = "work_file_limit"
	// CodeBusy answers an upload Core cannot take now without risking its own disk: another upload of the same file is running, the
	// computer has its transfers open, or the spool space of Core is taken. It is repeatable: the computer waits and sends again.
	CodeBusy wire.Code = "work_file_busy"
	// CodeUnsupportedType answers bytes of a type the media store does not keep (D-44).
	CodeUnsupportedType wire.Code = "work_file_unsupported_type"
)

// Authority is what the Orchestrator built from the verified personal worker of the signing host.
type Authority struct {
	OwnerID    string
	HostID     string
	Generation int64
}

// Valid reports whether the authority is complete.
func (a Authority) Valid() bool { return a.OwnerID != "" && a.HostID != "" && a.Generation >= 1 }

// Query returns the query parameters of the authority.
func (a Authority) Query() url.Values {
	q := url.Values{}
	q.Set(QueryOwner, a.OwnerID)
	q.Set(QueryHost, a.HostID)
	q.Set(QueryGeneration, strconv.FormatInt(a.Generation, 10))
	return q
}

// ParseAuthority reads the authority of a Core route from its query. A missing or malformed part is an incomplete
// authority, which [Authority.Valid] refuses.
func ParseAuthority(q url.Values) Authority {
	gen, _ := strconv.ParseInt(q.Get(QueryGeneration), 10, 64)
	return Authority{OwnerID: q.Get(QueryOwner), HostID: q.Get(QueryHost), Generation: gen}
}

// CorePath is the path of one file on the Core route; id must be a canonical uuid (the caller checks it).
func CorePath(fileID string) string { return CorePathPrefix + fileID }

// CoreTarget is the path and query of one file on the Core route, the target the machine assertion signs.
func CoreTarget(fileID string, a Authority) string {
	return CorePath(fileID) + "?" + a.Query().Encode()
}

// HostPath is the path of one file on the host route of hostID.
func HostPath(hostID, fileID string) string { return fmt.Sprintf(HostPathFormat, hostID, fileID) }

// Query parameters and values of the confirmation of an inbound file (POST of the file route, no body): the computer tells Core that
// it stored the bytes (delivered) or could not (failed, with a reason from the closed list of domain/workfile).
const (
	// QueryOutcome carries the outcome of a confirmation.
	QueryOutcome = "outcome"
	// QueryReason carries the reason of a failed confirmation.
	QueryReason = "reason"
	// QueryDirection says which file the confirmation is about: absent, an inbound file the computer received; DirectionOut, an
	// outbound file the computer cannot upload for good (only the outcome failed is possible, with its reason). A Core that does not know
	// the parameter answers a refusal of state, which the computer reads as "not supported" (IMPL-071 P7).
	QueryDirection = "direction"
	// DirectionOut is the value of QueryDirection for an outbound file.
	DirectionOut = "out"
	// OutcomeDelivered says the bytes are in the store of the computer.
	OutcomeDelivered = "delivered"
	// OutcomeFailed says the computer could not take the file.
	OutcomeFailed = "failed"
)

// ConfirmResponse answers an accepted confirmation: the state the file is in afterwards. Applied is false for a repeat or a late
// update, which changed nothing.
type ConfirmResponse struct {
	wire.Header
	FileID  string `json:"fileId"`
	State   string `json:"state"`
	Applied bool   `json:"applied"`
}

// PutResponse answers an accepted PUT: the file is stored. Replayed is true when it already was, with the same bytes.
type PutResponse struct {
	wire.Header
	FileID   string `json:"fileId"`
	MediaID  string `json:"mediaId"`
	State    string `json:"state"`
	Replayed bool   `json:"replayed"`
}
