// Package skillcatalogv1 is the machine contract of the catalog an assistant searches for skills (IMPL-085, D-195 item 8–13): Messenger
// asks Core to search and read for a turn and for the sections a session starts with; a computer reports the index of its own skills
// to Orchestrator, which relays it to Core for the computer's owner. No route carries the text or the path of a skill of a computer.
package skillcatalogv1

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// The sources of the catalog, as a search names them and an entry carries them. They are the values of the Core domain
// (domain/skillcatalog), repeated here because Messenger and the computer speak to Core only through this contract.
const (
	// SourceAny searches every source.
	SourceAny = "any"
	// SourceLibrary is the Breans library.
	SourceLibrary = "library"
	// SourceOwn is the owner's own skills.
	SourceOwn = "own"
	// SourceCommunity is the community skills.
	SourceCommunity = "community"
	// SourceComputer is the skills installed on the owner's computer.
	SourceComputer = "computer"
)

// The trust of an entry.
const (
	// TrustBreans marks a skill of the Breans library.
	TrustBreans = "breans"
	// TrustOwner marks the owner's own skill.
	TrustOwner = "owner"
	// TrustUntrusted marks a community skill or a skill of a computer.
	TrustUntrusted = "untrusted"
)

// The bounds of the contract; Core checks every one again.
const (
	// DefaultResults is the number of matches a search returns when the agent names none.
	DefaultResults = 8
	// MaxQueryBytes bounds the words of one search.
	MaxQueryBytes = 256
	// MaxNameBytes bounds the name of a skill of a computer.
	MaxNameBytes = 256
	// MaxDescriptionBytes bounds the description of a skill of a computer.
	MaxDescriptionBytes = 2048
	// MaxReportUpserts bounds the skills one part of a report adds or changes.
	MaxReportUpserts = 200
	// MaxReportRemoves bounds the skills one part of a report removes.
	MaxReportRemoves = 500
	// MaxComputerSkills bounds the skills one computer keeps in the catalog.
	MaxComputerSkills = 20000
	// ComputerRefPrefix starts the reference of a skill of a computer.
	ComputerRefPrefix = "pc:"
)

var (
	breansRefPattern   = regexp.MustCompile(`^skill:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	computerKeyPattern = regexp.MustCompile(`^[0-9a-f]{24}$`)
)

// IsComputerRef reports whether ref names a skill of a computer.
func IsComputerRef(ref string) bool {
	key, ok := strings.CutPrefix(ref, ComputerRefPrefix)
	return ok && computerKeyPattern.MatchString(key)
}

// ValidRef reports whether ref may name a skill: a skill of Breans or of a computer.
func ValidRef(ref string) bool { return breansRefPattern.MatchString(ref) || IsComputerRef(ref) }

// ValidSource reports whether source names a source a search may be narrowed to.
func ValidSource(source string) bool {
	switch source {
	case SourceAny, SourceLibrary, SourceOwn, SourceCommunity, SourceComputer:
		return true
	}
	return false
}

// HasSearchWords reports whether words hold a word Core searches by: letters or digits, two to 32 of them.
func HasSearchWords(words string) bool {
	if len(words) > MaxQueryBytes || !utf8.ValidString(words) {
		return false
	}
	for _, field := range strings.FieldsFunc(words, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if n := utf8.RuneCountInString(field); n >= 2 && n <= 32 {
			return true
		}
	}
	return false
}

// RouteClass is the service assertion route of the catalog calls.
const RouteClass = "skill-catalog"

// The routes of Core.
const (
	// SearchPath searches the catalog for a turn (Messenger→Core).
	SearchPath = wire.MachinePathPrefix + "skills:search"
	// ReadPath reads one skill for a turn and counts the read (Messenger→Core).
	ReadPath = wire.MachinePathPrefix + "skills:read"
	// SectionsPath lists the sections a new session of the owner starts with (Messenger→Core).
	SectionsPath = wire.MachinePathPrefix + "skills:sections"
	// OwnNamesPath returns enabled names for the owner's new session.
	OwnNamesPath = wire.MachinePathPrefix + "skills:own-names"
	// ReadRecordPath counts a read Messenger handed to a turn (Messenger→Core).
	ReadRecordPath = wire.MachinePathPrefix + "skills:read-record"
	// TurnEndPath reports a turn that ended normally, whose reads count as a success of the owner (Messenger→Core).
	TurnEndPath = wire.MachinePathPrefix + "skills:turn-end"
	// ComputerSyncPath applies one part of a computer's report of its skills (Orchestrator→Core).
	ComputerSyncPath = wire.MachinePathPrefix + "skills:computer-sync"
)

// HostSyncRoute is the route on which a personal computer reports the index of its skills to Orchestrator.
const HostSyncRoute = wire.MachinePathPrefix + "hosts/{host}/skills:sync"

// HostSyncPath returns the route on which the computer hostID reports its skills.
func HostSyncPath(hostID string) string {
	return fmt.Sprintf(wire.MachinePathPrefix+"hosts/%s/skills:sync", hostID)
}

// The statuses of a sync answer.
const (
	// SyncApplied means the part was applied.
	SyncApplied = "applied"
	// SyncNeedFull means the part did not continue what the catalog holds: the computer reports all its skills in a full scan.
	SyncNeedFull = "need_full"
)

// Entry is one skill of the catalog as a turn sees it. Trust is breans, owner or untrusted; no value grants a right.
type Entry struct {
	Ref         string `json:"ref"`
	Source      string `json:"source"`
	Trust       string `json:"trust"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Section     string `json:"section,omitempty"`
	Digest      string `json:"digest"`
	Revision    int    `json:"revision,omitempty"`
	Verified    bool   `json:"verified,omitempty"`
}

// Command is one structured command of a skill of Breans, with its exact command line (D-137 item 4).
type Command struct {
	Name         string   `json:"name"`
	Purpose      string   `json:"purpose,omitempty"`
	WhenToUse    string   `json:"whenToUse,omitempty"`
	Command      string   `json:"command"`
	Arguments    []string `json:"arguments,omitempty"`
	ChangesState bool     `json:"changesState,omitempty"`
	// Params are the arguments with their descriptions and whether each is required, exactly as the skill declares them: a helper
	// runs the command with the same fingerprint Work gives it, so the owner's decision on it holds in both (IMPL-085, D-137).
	Params []CommandArgument `json:"params,omitempty"`
	// ChecksResult, ChecksBatch and ImageOutputVersion are the parts of the command's fingerprint beyond its words (workrole.Tool).
	ChecksResult bool `json:"checksResult,omitempty"`
	ChecksBatch  bool `json:"checksBatch,omitempty"`
	// Variables lists the registry names required by this command. Values never travel with a tool.
	Variables          []string `json:"variables,omitempty"`
	ImageOutputVersion int      `json:"imageOutputVersion,omitempty"`
}

// CommandArgument is one argument of a command of a skill.
type CommandArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required"`
}

// SearchRequest is one search of a turn: the owner of the conversation, the computer the turn runs on ("" when it runs elsewhere),
// the words, the source and the number of matches.
type SearchRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	HostID  string `json:"hostId,omitempty"`
	Query   string `json:"query"`
	Source  string `json:"source"`
	Limit   int    `json:"limit"`
}

// SearchResponse holds the best matches, best first.
type SearchResponse struct {
	wire.Header
	Entries []Entry `json:"entries"`
}

// ReadRequest is one read of a skill by a turn under its tool call key. HaveDigest is the digest the computer holds in its cache: an
// unchanged skill of Breans comes back without its text.
type ReadRequest struct {
	wire.Header
	OwnerID    string `json:"ownerId"`
	HostID     string `json:"hostId,omitempty"`
	Ref        string `json:"ref"`
	ActionKey  string `json:"actionKey"`
	HaveDigest string `json:"haveDigest,omitempty"`
}

// ReadResponse is the skill read. Body and Commands are set for a skill of Breans whose digest differs from HaveDigest; a skill of a
// computer has neither, its text is read from the computer's disk.
type ReadResponse struct {
	wire.Header
	Entry            Entry     `json:"entry"`
	RevisionID       string    `json:"revisionId,omitempty"`
	TrustedToolNames []string  `json:"trustedToolNames,omitempty"`
	Unchanged        bool      `json:"unchanged,omitempty"`
	Body             string    `json:"body,omitempty"`
	Commands         []Command `json:"commands,omitempty"`
}

// ReadRecordRequest counts one read a turn was handed, once under its call key (IMPL-085 review F11).
type ReadRecordRequest struct {
	wire.Header
	OwnerID   string `json:"ownerId"`
	HostID    string `json:"hostId,omitempty"`
	Ref       string `json:"ref"`
	ActionKey string `json:"actionKey"`
}

// TurnEndRequest reports a turn of the owner that ended normally; TurnKey is the thread and the turn of its tool call keys.
type TurnEndRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	TurnKey string `json:"turnKey"`
}

// Ack answers a call that returns nothing but its acceptance.
type Ack struct {
	wire.Header
}

// SectionsRequest asks for the sections of the owner's catalog.
type SectionsRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
}

// Section is one section of the catalog.
type Section struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// SectionsResponse lists the sections in their order.
type SectionsResponse struct {
	wire.Header
	Sections []Section `json:"sections"`
}

// ComputerSkill is what a computer reports of one skill: the key it chose, the name, the description and the fingerprint; never a tag, a text or a path (IMPL-085 review F05).
type ComputerSkill struct {
	Origin      string `json:"origin,omitempty"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Digest      string `json:"digest"`
}

// ComputerFolder names an authorized directory without disclosing its path.
type ComputerFolder struct {
	Name     string `json:"name"`
	Writable bool   `json:"writable"`
}

// ComputerReport is one part of a computer's report: a part of a full scan (ScanID; Reset on the first, Done on the last) or a change
// on top of the version Base the computer last got.
type ComputerReport struct {
	wire.Header
	Switches bool             `json:"switches,omitempty"`
	Folders  []ComputerFolder `json:"folders,omitempty"`
	ScanID   string           `json:"scanId,omitempty"`
	Reset    bool             `json:"reset,omitempty"`
	Done     bool             `json:"done,omitempty"`
	Base     int64            `json:"base"`
	Upserts  []ComputerSkill  `json:"upserts"`
	Removes  []string         `json:"removes"`
}

// ComputerSyncRequest is the report Orchestrator relays to Core with the owner and the computer it checked.
type ComputerSyncRequest struct {
	wire.Header
	OwnerID string         `json:"ownerId"`
	HostID  string         `json:"hostId"`
	Report  ComputerReport `json:"report"`
}

// ComputerSyncResponse answers a part of a report: applied with the version the catalog holds, or need_full.
type ComputerSyncResponse struct {
	wire.Header
	// Off lists disabled local keys. A nil list does not establish that the computer may use skills.
	Off     []string `json:"off,omitzero"`
	Status  string   `json:"status"`
	Version int64    `json:"version"`
	Skills  int      `json:"skills"`
}

// OwnNamesResponse contains enabled names and the refs to stop using in an existing session.
type OwnNamesResponse struct {
	Disabled []string `json:"disabled,omitempty"`
	wire.Header
	Names []string `json:"names"`
}
