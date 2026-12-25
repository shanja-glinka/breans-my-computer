// Package localdiscussion admits authenticated operations of private, offline Discussion threads.
package localdiscussion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
)

// Errors distinguish malformed requests, revoked authority and conflicts.
var (
	ErrInvalid      = errors.New("invalid local Discussion request")
	ErrUnauthorized = errors.New("local Discussion authority is unavailable")
	ErrConflict     = errors.New("local Discussion action conflicts with the current state or receipt")
	ErrCapacity     = errors.New("active local schedule capacity is reached")
)

// Bounds of one private Discussion and its native execution leases.
const (
	MaxPage          = 48
	MaxMembers       = 16
	MaxTextBytes     = 4096
	MaxPlanRuns      = 10
	MinRepeatMinutes = 15
	MaxSchedule      = 30 * 24 * time.Hour
	RoundWindow      = 15 * time.Minute
	LeaseWindow      = 5 * time.Minute
)

// Command contains validated input, immutable authority and the fingerprint used for replay.
type Command struct {
	Room, Actor, ID      string
	Secret, MemberSecret [32]byte
	Fingerprint          [32]byte
	Call                 localdiscussionv1.Call
}

// Store settles one operation of the local Discussion in its write transaction.
type Store interface {
	ApplyLocalDiscussion(context.Context, Command) (localdiscussionv1.Answer, error)
}

// Service validates client commands and delegates private state changes to the store.
type Service struct {
	store Store
}

// New wires the validated Discussion entry point.
func New(store Store) *Service { return &Service{store: store} }

// Execute validates and applies one authenticated native or human operation.
func (s *Service) Execute(ctx context.Context, actor, id string, in localdiscussionv1.Input) (localdiscussionv1.Answer, error) {
	secret, ok := SecretDigest(in.Secret)
	if !ok {
		return localdiscussionv1.Answer{}, ErrUnauthorized
	}
	if !ValidID(in.DiscussionID) || !ValidID(actor) || !ValidID(id) || !validCall(in.Call) {
		return localdiscussionv1.Answer{}, ErrInvalid
	}
	call := in.Call
	var memberSecret [32]byte
	if call.Action == "grant" {
		memberSecret, ok = SecretDigest(call.MemberKey)
		if !ok || memberSecret == secret {
			return localdiscussionv1.Answer{}, ErrInvalid
		}
		call.MemberKey = ""
	}
	raw, err := json.Marshal(call)
	if err != nil {
		return localdiscussionv1.Answer{}, ErrInvalid
	}
	return s.store.ApplyLocalDiscussion(ctx, Command{
		Room: in.DiscussionID, Actor: actor, ID: id, Secret: secret, MemberSecret: memberSecret,
		Fingerprint: sha256.Sum256(append(raw, memberSecret[:]...)), Call: call,
	})
}

// SecretDigest reads a 32-byte local bearer in hex, the same size as the existing native Work credentials.
func SecretDigest(s string) ([32]byte, bool) {
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(raw), true
}

// ValidID checks the identifier alphabet shared by the standalone adapters.
func ValidID(s string) bool {
	return s != "" && len(s) <= 64 && strings.IndexFunc(s, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.", r)
	}) < 0
}

func validText(s string, maxBytes int) bool {
	return len(s) <= maxBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != ""
}

func validCall(c localdiscussionv1.Call) bool {
	if (c.MemberKey != "" && c.Action != "grant") || len(c.Result) > 24<<10 || c.After < 0 {
		return false
	}
	switch c.Action {
	case "create":
		return c.RLimit >= 0 && c.RLimit <= 4 && validText(c.Title, 160)
	case "grant":
		return ValidID(c.MemberID) && validPlanGrant(c)
	case "revoke":
		return ValidID(c.MemberID)
	case "human_post":
		return validText(c.Text, MaxTextBytes) && (c.RecipientID == "" || ValidID(c.RecipientID))
	case "view", "claim_turn", "claim_plan":
		return true
	case "complete_turn":
		return ValidID(c.TaskID) && ValidID(c.ClaimID) && len(c.Result) > 0
	case "schedule":
		return ValidID(c.PlanID) && validText(c.Text, MaxTextBytes) && validPlanSchedule(c)
	case "plan_status":
		return ValidID(c.PlanID)
	case "signal":
		return ValidID(c.PlanID) && ValidID(c.ArmID) && ValidID(c.EventKey)
	case "quiet", "cancel_plan":
		return ValidID(c.PlanID) && (c.Action != "quiet" || ValidID(c.ClaimID))
	default:
		return false
	}
}

func validPlanGrant(c localdiscussionv1.Call) bool {
	if c.PlanUntilMS == 0 {
		return (c.MemberKind == "human" || c.MemberKind == "agent") && c.PlanMaxRuns == 0 && c.EventKey == ""
	}
	return c.MemberKind == "agent" && c.PlanUntilMS > 0 && c.PlanMaxRuns >= 0 && c.PlanMaxRuns <= MaxPlanRuns &&
		(c.EventKey == "" || ValidID(c.EventKey))
}

func validPlanSchedule(c localdiscussionv1.Call) bool {
	if c.PlanMaxRuns < 0 || c.PlanMaxRuns > MaxPlanRuns {
		return false
	}
	switch c.PlanKind {
	case "", "once":
		return c.DueMS > 0 && c.PlanMaxRuns <= 1 && c.EventKey == "" && c.IntervalMinutes == 0
	case "repeat":
		return c.DueMS > 0 && c.PlanMaxRuns >= 2 && c.EventKey == "" &&
			c.IntervalMinutes >= MinRepeatMinutes && c.IntervalMinutes <= int(MaxSchedule/time.Minute)
	case "event":
		return c.DueMS == 0 && ValidID(c.EventKey) && c.IntervalMinutes == 0
	default:
		return false
	}
}
