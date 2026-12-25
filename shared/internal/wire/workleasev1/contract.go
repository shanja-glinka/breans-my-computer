package workleasev1

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

const (
	// Capability identifies a compatible protected broker and Workcore pair.
	Capability = "work_local_lease_v1"
	// LeaseControl identifies the lease issuance and settlement protocol.
	LeaseControl = "lease_control_v1"
	// LocalWork identifies the protected local broker protocol.
	LocalWork = "local_work_v1"
	// MaxIDBytes equals the existing Work Bridge identifier bound.
	MaxIDBytes = 128
	// MaxWireBytes bounds one phase 4 message before decoding.
	MaxWireBytes = 1 << 20
	// MaxBatch bounds one control, settlement or cursor batch.
	MaxBatch = 64
	// MaxProofBytes bounds an opaque signed assertion.
	MaxProofBytes = 4096
	// MaxTextBytes bounds one canonical text or tool argument body.
	MaxTextBytes = 64 << 10
	// MaxTurns is the pilot limit on starts allotted to one lease.
	MaxTurns = 4
	// MaxParallel is the pilot limit on concurrent turns per lease.
	MaxParallel = 2
	// MaxLeaseAge is the pilot duration of a lease.
	MaxLeaseAge = 30 * time.Minute
	// MaxFreshness is the greatest lifetime of a host sync grant.
	MaxFreshness = 10 * time.Second
	// SyncInterval is the normal cadence of live grant refresh.
	SyncInterval = 3 * time.Second
)

// ErrInvalid identifies a missing, invalid or inconsistent wire fact.
var ErrInvalid = errors.New("invalid work v1 contract")

// Message is a versioned request or receipt with structural validation.
type Message interface {
	wire.Versioned
	Validate() error
}

// Decode reads one bounded message, rejecting unknown and duplicate fields,
// malformed UTF-8, trailing data and unsupported versions.
func Decode(r io.Reader, dst Message) error {
	raw, err := io.ReadAll(io.LimitReader(r, MaxWireBytes+1))
	if err != nil {
		return err
	}
	if err := StrictJSON(raw, dst); err != nil {
		return err
	}
	if err := wire.CheckVersion(dst.ContractVersion()); err != nil {
		return err
	}
	return dst.Validate()
}

// StrictJSON decodes one bounded, strictly named JSON object into dst.
func StrictJSON(raw []byte, dst any) error {
	if len(raw) > MaxWireBytes {
		return ErrInvalid
	}
	raw = bytes.Trim(raw, " \t\r\n")
	if len(raw) == 0 || raw[0] != '{' {
		return ErrInvalid
	}
	if err := jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
		return ErrInvalid
	}
	if !presentJSON(raw, reflect.TypeOf(dst)) {
		return ErrInvalid
	}
	return nil
}

// presentJSON distinguishes omitted and null values from valid zero values.
// Typed fields use their JSON tag's required/optional distinction. RawMessage
// is validated by the operation that owns its schema.
func presentJSON(raw json.RawMessage, typ reflect.Type) bool {
	if bytes.Equal(raw, []byte("null")) {
		return false
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == reflect.TypeFor[json.RawMessage]() || typ == reflect.TypeFor[time.Time]() || typ == reflect.TypeFor[[]byte]() {
		return true
	}
	switch typ.Kind() {
	case reflect.Struct:
		var values map[string]json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil || values == nil {
			return false
		}
		fields := make(map[string]wireField)
		collectWireFields(typ, fields)
		for name, field := range fields {
			value, ok := values[name]
			if (!ok && field.required) || (ok && !presentJSON(value, field.typ)) {
				return false
			}
		}
	case reflect.Slice:
		var values []json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil {
			return false
		}
		for _, value := range values {
			if !presentJSON(value, typ.Elem()) {
				return false
			}
		}
	}
	return true
}

type wireField struct {
	typ      reflect.Type
	required bool
}

func collectWireFields(typ reflect.Type, dst map[string]wireField) {
	for field := range typ.Fields() {
		tag := field.Tag.Get("json")
		if field.Anonymous && tag == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				collectWireFields(embedded, dst)
			}
		}
	}
	for field := range typ.Fields() {
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" && field.IsExported() {
			dst[name] = wireField{typ: field.Type, required: options == ""}
		}
	}
}

// Canonical encodes a typed DTO in declared field order, using compact Go
// JSON encoding. The caller supplies only the fields covered by the digest.
func Canonical(value any) ([]byte, error) {
	return json.Marshal(value)
}

// Digest binds canonical bytes as lowercase sha256 with the Bridge prefix.
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// DigestOf returns the digest of a typed canonical value.
func DigestOf(value any) (string, error) {
	raw, err := Canonical(value)
	if err != nil {
		return "", err
	}
	return Digest(raw), nil
}

// ValidDigest accepts only lowercase sha256 digests with their wire prefix.
func ValidDigest(value string) bool {
	hexPart, ok := strings.CutPrefix(value, "sha256:")
	return ok && len(hexPart) == 64 && strings.IndexFunc(hexPart, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) == -1
}

// ValidIDs checks nonempty, bounded UTF-8 identifiers without control or space.
func ValidIDs(ids ...string) bool {
	for _, id := range ids {
		if id == "" || len(id) > MaxIDBytes || !utf8.ValidString(id) || strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return false
		}
	}
	return true
}

// ValidTime checks a positive UTC wall-clock timestamp.
func ValidTime(at time.Time) bool {
	_, offset := at.Zone()
	return !at.IsZero() && offset == 0 && at.Year() > 0 && at.Year() <= 9999
}

// WorkScope names a frozen binding and route independently of the current route.
type WorkScope struct {
	OwnerID        string `json:"ownerId"`
	WorkID         string `json:"workId"`
	ContainerID    string `json:"containerId"`
	ConversationID string `json:"conversationId"`
	BindingEpoch   int64  `json:"bindingEpoch"`
	RouteEpoch     int64  `json:"routeEpoch"`
}

// Valid checks the completeness of a scope.
func (s WorkScope) Valid() bool {
	return ValidIDs(s.OwnerID, s.WorkID, s.ContainerID, s.ConversationID) && s.BindingEpoch > 0 && s.RouteEpoch > 0
}

// HostScope binds one personal host and active provider login generation.
type HostScope struct {
	HostID                  string `json:"hostId"`
	BrokerInstance          string `json:"brokerInstance"`
	PrincipalID             string `json:"principalId"`
	WorkerGeneration        int64  `json:"workerGeneration"`
	CredentialVersion       int64  `json:"credentialVersion"`
	HostPolicyGeneration    int64  `json:"hostPolicyGeneration"`
	ProviderScopeGeneration int64  `json:"providerScopeGeneration"`
}

// Valid checks a scope for a particular broker and current login epoch.
func (s HostScope) Valid() bool {
	return ValidIDs(s.HostID, s.BrokerInstance, s.PrincipalID) && s.WorkerGeneration > 0 &&
		s.CredentialVersion > 0 && s.HostPolicyGeneration > 0 && s.ProviderScopeGeneration > 0
}

// Route identifies the immutable dispatch lane of an execution request.
type Route string

const (
	// RouteGrantVersion is the negotiated extension for presenting route grants.
	RouteGrantVersion = 2
	// RouteLocal designates the protected local broker.
	RouteLocal Route = "l"
	// RouteBridge designates per-attempt Bridge admission.
	RouteBridge Route = "b"
)

// RoutedExecutionID reports whether the key uses the routed namespace. It
// does not prove a grant, a scope, or even a canonical key.
func RoutedExecutionID(id string) bool {
	hash, _, ok := strings.Cut(id, ":")
	return ok && ValidDigest("sha256:"+hash)
}

// ExecutionEpoch returns the route epoch and lane a canonical routed run key names; ok is false for any other id. It checks the shape
// only: the authority of a key is its signed grant.
func ExecutionEpoch(id string) (epoch int64, route Route, ok bool) {
	parts := strings.Split(id, ":")
	if len(parts) != 4 || !ValidDigest("sha256:"+parts[0]) {
		return 0, "", false
	}
	epoch, err := strconv.ParseInt(parts[1], 10, 64)
	route = Route(parts[2])
	if err != nil || epoch < 1 || (route != RouteLocal && route != RouteBridge) {
		return 0, "", false
	}
	counter, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || counter < 1 {
		return 0, "", false
	}
	return epoch, route, true
}

// RouteGrant is the Core-issued scope and counter range that authorizes one lane.
// Proof is a signed assertion over the canonical claims; it is opaque to this
// package and must be authenticated by the receiving owner.
type RouteGrant struct {
	Scope        WorkScope `json:"scope"`
	Route        Route     `json:"route"`
	FirstCounter int64     `json:"firstCounter"`
	LastCounter  int64     `json:"lastCounter"`
	Proof        string    `json:"proof"`
}

// Valid checks the grant's syntactic bounds.
func (g RouteGrant) Valid() bool {
	return g.Scope.Valid() && (g.Route == RouteLocal || g.Route == RouteBridge) &&
		g.FirstCounter > 0 && g.LastCounter >= g.FirstCounter && g.Proof != "" && len(g.Proof) <= MaxProofBytes
}

// ExecutionID formats a routed key with a full lowercase work hash, decimal
// epoch, lane and decimal counter. It assigns no authority.
func ExecutionID(workID string, epoch int64, route Route, counter int64) (string, error) {
	if !ValidIDs(workID) || epoch < 1 || counter < 1 || (route != RouteLocal && route != RouteBridge) {
		return "", ErrInvalid
	}
	hash := strings.TrimPrefix(Digest([]byte(workID)), "sha256:")
	return hash + ":" + strconv.FormatInt(epoch, 10) + ":" + string(route) + ":" + strconv.FormatInt(counter, 10), nil
}

// Contains reports whether id is a canonical key in the signed counter range.
func (g RouteGrant) Contains(id string) bool {
	if !g.Valid() || !ValidIDs(id) {
		return false
	}
	// The final colon is required; the canonical reconstruction checks all four components.
	_, counterText, found := strings.CutLast(id, ":")
	if !found {
		return false
	}
	counter, err := strconv.ParseInt(counterText, 10, 64)
	if err != nil || counter < g.FirstCounter || counter > g.LastCounter {
		return false
	}
	expected, err := ExecutionID(g.Scope.WorkID, g.Scope.RouteEpoch, g.Route, counter)
	return err == nil && expected == id
}
