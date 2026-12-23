// Package answerpassport describes compact historical answer evidence without
// storing instructions, source bodies, credentials or provider authority.
package answerpassport

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// ErrInvalid reports an unsupported or oversized compact evidence record.
var ErrInvalid = errors.New("invalid answer passport")

// MaxBytes bounds a complete retained passport, including its JSON structure.
const MaxBytes = 8192

// Evidence identifies where a value was recorded, without claiming influence.
type Evidence string

// Supported evidence kinds distinguish frozen selections from reported runtime.
const (
	Unrecorded       Evidence = "unrecorded"
	OriginSnapshot   Evidence = "origin_snapshot"
	ExecutorReported Evidence = "executor_reported"
	NativeJournal    Evidence = "native_journal"
	NativeLaunchLink Evidence = "native_launch_link"
	LaunchConfigured Evidence = "launch_configured"
)

// RouteNotes is how the message of a conversation answer went (D-166 item 2), read from the answer's task when the passport is
// read and never stored: it is outside the retained JSON, so the stored evidence stays exactly what it was.
type RouteNotes struct {
	// Delivery is queued, typed, answering, answered, undelivered or input_outcome_unknown on the session route; empty on a chat turn.
	Delivery string
	// Take is session_resumed, session_renewed or session_restarted; empty otherwise.
	Take string
	// Fallback is the safe reason an ordinary chat turn answered although the session leads, or "other"; empty otherwise.
	Fallback string
	// SourceRevision is the version of the message the task was accepted from; empty when unknown.
	SourceRevision string
	// Basis is changed or unrecorded when the answer's recorded basis is not the current one; empty otherwise.
	Basis string
	// SummaryUsed reports that the turn went with the conversation summary instead of the long history (D-164).
	SummaryUsed bool
	// Compaction is the context compaction mode of the turn (D-164 item 3, 5): summary, native_unverified (a session whose CLI's own
	// compaction is not verified for the pinned version), native_disabled (CLI compaction is disabled), or none; empty when unknown.
	Compaction string
}

// Passport is the versioned non-body record of one selected published answer.
// Empty strings and nil versions mean unknown, never current defaults.
type Passport struct {
	// Notes is filled by the reader of a conversation answer; it is not part of the retained evidence.
	Notes           *RouteNotes `json:"-"`
	V               int         `json:"v"`
	Route           string      `json:"route"`
	Coverage        string      `json:"coverage"`
	Executor        string      `json:"executor,omitempty"`
	RequestedModel  string      `json:"requestedModel,omitempty"`
	RequestedEffort string      `json:"requestedEffort,omitempty"`
	// Effective runtime is the exact Core-authorized tuple for this answer. It
	// is separate from requested pins and provider-reported evidence.
	EffectiveExecutor       string  `json:"effectiveExecutor,omitempty"`
	EffectiveModel          string  `json:"effectiveModel,omitempty"`
	EffectiveEffort         *string `json:"effectiveEffort,omitempty"`
	RuntimeResolutionReason string  `json:"runtimeResolutionReason,omitempty"`
	ReportedModel           string  `json:"reportedModel,omitempty"`
	ReportedEffort          string  `json:"reportedEffort,omitempty"`
	// RuntimeVerified distinguishes explicit parse evidence from older records
	// that accidentally labelled configured/fallback model identity as reported.
	RuntimeVerified   bool     `json:"runtimeVerified,omitempty"`
	RuntimeEvidence   Evidence `json:"runtimeEvidence"`
	BehaviorVersion   *int64   `json:"behaviorVersion,omitempty"`
	BehaviorEvidence  Evidence `json:"behaviorEvidence"`
	ProfileID         string   `json:"profileId,omitempty"`
	ProfileVersion    *int64   `json:"profileVersion,omitempty"`
	SourceID          string   `json:"sourceId,omitempty"`
	SourceVersion     *int64   `json:"sourceVersion,omitempty"`
	ProfileMode       string   `json:"profileMode,omitempty"`
	PackageDelivery   string   `json:"packageDelivery"`
	ContextRevisionID string   `json:"contextRevisionId,omitempty"`
	ContextMode       string   `json:"contextMode,omitempty"`
	Channel           string   `json:"channel"`
	ChannelEvidence   Evidence `json:"channelEvidence"`
	Limitations       []string `json:"limitations"`
}

// Unknown creates an explicitly incomplete historical record for a known route.
func Unknown(route string) Passport {
	return Passport{
		V: 1, Route: route, Coverage: "unrecorded", RuntimeEvidence: Unrecorded,
		BehaviorEvidence: Unrecorded, PackageDelivery: "unrecorded", Channel: "unrecorded",
		ChannelEvidence: Unrecorded, Limitations: []string{"legacy_metadata_missing"},
	}
}

// AddLimitation appends a known limitation once, retaining deterministic order.
func (p *Passport) AddLimitation(code string) {
	if slices.Contains(p.Limitations, code) {
		return
	}
	p.Limitations = append(p.Limitations, code)
}

// Report records authenticated executor metadata independently of selections.
func (p *Passport) Report(model, channel string) {
	if model != "" && len(model) <= 256 && !strings.ContainsAny(model, "\r\n\x00") {
		p.ReportedModel, p.RuntimeEvidence = model, ExecutorReported
		p.RuntimeVerified = true
		p.removeLimitation("runtime_unrecorded")
	}
	// Normalize the established executor spelling at the passport boundary.
	if channel == "user-prefix" {
		channel = "user_prefix"
	}
	switch channel {
	case "system", "user_prefix":
		p.Channel, p.ChannelEvidence = channel, ExecutorReported
		p.removeLimitation("channel_unrecorded")
	default:
		p.AddLimitation("channel_unrecorded")
	}
	if p.ReportedModel == "" {
		p.AddLimitation("runtime_unrecorded")
	}
	if p.Coverage == "unrecorded" && (p.ReportedModel != "" || p.Channel != "unrecorded") {
		p.Coverage = "partial"
	}
}

// NormalizeRuntime clears legacy runtime values without explicit parse provenance.
// It retains separately recorded selections, delivery and channel evidence.
func (p *Passport) NormalizeRuntime() {
	if p.RuntimeVerified {
		return
	}
	if p.ReportedModel != "" || p.ReportedEffort != "" || p.RuntimeEvidence != Unrecorded {
		p.ReportedModel, p.ReportedEffort, p.RuntimeEvidence = "", "", Unrecorded
		p.AddLimitation("runtime_unrecorded")
		if p.Coverage == "recorded" {
			p.Coverage = "partial"
		}
	}
}

// ReportNative records exact supported journal-turn values, not launch selections.
func (p *Passport) ReportNative(model, effort string) {
	valid := func(s string) bool { return s != "" && len(s) <= 256 && !strings.ContainsAny(s, "\r\n\x00") }
	if valid(model) {
		p.ReportedModel = model
	}
	if valid(effort) {
		p.ReportedEffort = effort
	}
	if p.ReportedModel != "" || p.ReportedEffort != "" {
		p.RuntimeEvidence, p.RuntimeVerified = NativeJournal, true
		p.Coverage = "partial"
	}
	if p.ReportedModel != "" && p.ReportedEffort != "" {
		p.RemoveLimitation("runtime_unrecorded")
	} else {
		p.AddLimitation("runtime_unrecorded")
	}
}

// RemoveLimitation clears a gap only after that value was recovered exactly.
func (p *Passport) RemoveLimitation(code string) {
	kept := p.Limitations[:0]
	for _, v := range p.Limitations {
		if v != code {
			kept = append(kept, v)
		}
	}
	p.Limitations = kept
}

func (p *Passport) removeLimitation(code string) { p.RemoveLimitation(code) }

// Validate rejects unknown schemas, enum values, negative versions and bodies.
func (p Passport) Validate() error {
	if p.V != 1 || !oneOf(p.Route, "thread", "chat", "session") || !oneOf(p.Coverage, "recorded", "partial", "unrecorded") ||
		!oneOf(p.PackageDelivery, "included", "omitted", "unrecorded") || !oneOf(p.Channel, "system", "user_prefix", "unrecorded") ||
		!validEvidence(p.RuntimeEvidence) || !validEvidence(p.BehaviorEvidence) || !validEvidence(p.ChannelEvidence) || len(p.Limitations) > 16 {
		return ErrInvalid
	}
	for _, n := range []*int64{p.BehaviorVersion, p.ProfileVersion, p.SourceVersion} {
		if n != nil && *n < 1 {
			return ErrInvalid
		}
	}
	for _, s := range []string{p.Executor, p.RequestedModel, p.RequestedEffort, p.EffectiveExecutor, p.EffectiveModel, p.ReportedModel, p.ReportedEffort, p.ProfileID, p.SourceID, p.ProfileMode, p.ContextRevisionID, p.ContextMode} {
		if len(s) > 256 || strings.ContainsAny(s, "\r\n\x00") {
			return ErrInvalid
		}
	}
	if p.EffectiveEffort != nil && (len(*p.EffectiveEffort) > 256 || strings.ContainsAny(*p.EffectiveEffort, "\r\n\x00")) {
		return ErrInvalid
	}
	effectiveCount := 0
	if p.EffectiveExecutor != "" {
		effectiveCount++
	}
	if p.EffectiveModel != "" {
		effectiveCount++
	}
	if p.EffectiveEffort != nil {
		effectiveCount++
	}
	if (effectiveCount != 0 && effectiveCount != 3) ||
		(p.RuntimeResolutionReason != "" && p.RuntimeResolutionReason != "platform_default") ||
		(p.RuntimeResolutionReason != "" && effectiveCount != 3) {
		return ErrInvalid
	}
	for _, code := range p.Limitations {
		if !oneOf(code, "legacy_metadata_missing", "default_unrecorded", "runtime_unrecorded", "channel_unrecorded", "profile_metadata_missing", "behavior_metadata_missing", "native_resume_basis_unknown", "native_delivery_unrecorded", "context_metadata_missing") {
			return ErrInvalid
		}
	}
	if p.RuntimeEvidence != Unrecorded && p.ReportedModel == "" && p.ReportedEffort == "" {
		return ErrInvalid
	}
	if p.RuntimeVerified && (p.RuntimeEvidence != ExecutorReported && p.RuntimeEvidence != NativeJournal || p.ReportedModel == "" && p.ReportedEffort == "") {
		return ErrInvalid
	}
	if p.BehaviorEvidence != Unrecorded && p.BehaviorVersion == nil {
		return ErrInvalid
	}
	if (p.Channel == "unrecorded") != (p.ChannelEvidence == Unrecorded) {
		return ErrInvalid
	}
	return nil
}

// Encode validates and bounds the complete record before persistence.
func Encode(p Passport) ([]byte, error) {
	p.NormalizeRuntime()
	if err := p.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(p)
	if err != nil || len(b) > MaxBytes {
		return nil, ErrInvalid
	}
	return b, nil
}

// Decode accepts strict version1 JSON only; invalid legacy records stay unknown.
func Decode(b []byte) (*Passport, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b) > MaxBytes {
		return nil, ErrInvalid
	}
	var p Passport
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || p.Validate() != nil {
		return nil, ErrInvalid
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return nil, ErrInvalid
	}
	p.NormalizeRuntime()
	if p.Validate() != nil {
		return nil, ErrInvalid
	}
	return &p, nil
}

func validEvidence(e Evidence) bool {
	return oneOf(string(e), string(Unrecorded), string(OriginSnapshot), string(ExecutorReported), string(NativeJournal), string(NativeLaunchLink), string(LaunchConfigured))
}

func oneOf(s string, values ...string) bool {
	return slices.Contains(values, s)
}
