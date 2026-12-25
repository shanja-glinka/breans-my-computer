package work

import (
	"fmt"
	"strings"
	"time"
)

const (
	projectDeliveryMaxAgeMs    = 15 * 60 * 1000
	projectDeliveryClockSkewMs = 30 * 1000
)

// ProjectDeliveryScope identifies the exact external release being observed.
type ProjectDeliveryScope struct {
	Repository  string `json:"repository"`
	Ref         string `json:"ref"`
	Environment string `json:"environment"`
	Job         string `json:"job"`
}

// Valid reports whether every release label is bounded and contains no credentials or control characters.
func (s ProjectDeliveryScope) Valid() bool {
	return validProjectDeliveryLabel(s.Repository) && validProjectDeliveryLabel(s.Ref) && strings.HasPrefix(s.Ref, "refs/") &&
		validProjectDeliveryLabel(s.Environment) && validProjectDeliveryLabel(s.Job)
}

func validProjectDeliveryLabel(label string) bool {
	return label != "" && len(label) <= 160 && strings.Trim(label, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._:/-") == ""
}

// ValidProjectDeliveryMonitor reports whether digest names an explicitly pinned monitor.
func ValidProjectDeliveryMonitor(digest string) bool {
	return len(digest) == 64 && isLowerHex(digest)
}

func isLowerHex(value string) bool {
	return strings.Trim(value, "0123456789abcdef") == ""
}

// ProjectDeliveryObservation is a host-verified result for the pinned milestone.
// Failed identifies an explicitly false milestone whose prerequisites passed.
// An unavailable or inconclusive source produces no observation.
type ProjectDeliveryObservation struct {
	Proof  ProjectDeliveryProof
	Failed string
}

// Valid reports whether the trusted observation has an exact target and an outcome.
func (o ProjectDeliveryObservation) Valid(target, monitor string, nowMs int64) bool {
	switch target {
	case "publish", "ci", "install", "health":
	default:
		return false
	}
	p := o.Proof
	if !p.Fresh(nowMs) || p.Target != target || p.ToolDigest != monitor || !p.validMetadata() {
		return false
	}
	if o.Failed == "" {
		return p.SatisfiesMonitor(target, monitor)
	}
	for _, step := range [...]struct {
		name string
		ok   bool
	}{{"publish", p.Published}, {"ci", p.CIPassed}, {"install", p.Installed}, {"health", p.Healthy}} {
		if !step.ok {
			return step.name == o.Failed
		}
		if step.name == target {
			return false
		}
	}
	return false
}

func (o ProjectDeliveryObservation) failureDescription() string {
	p := o.Proof
	return fmt.Sprintf("The pinned monitor confirmed %s failed (required %s) for commit %s, repository %s, ref %s, environment %s, job %s, run %s, at %s. Receipt %s.",
		o.Failed, p.Target, p.Version, p.Scope.Repository, p.Scope.Ref, p.Scope.Environment, p.Scope.Job, p.RunID,
		time.UnixMilli(p.ObservedAtMs).UTC().Format(time.RFC3339), p.ReceiptDigest)
}

// ProjectDeliveryProof records the host's read-only check of one integrated commit.
// The original observations remain separate from this receipt.
type ProjectDeliveryProof struct {
	Target        string
	Version       string
	ToolDigest    string // SHA-256 of the owner-pinned monitor configuration.
	ReceiptDigest string
	Scope         ProjectDeliveryScope
	ObservedAtMs  int64
	RunID         string
	Published     bool
	CIPassed      bool
	Installed     bool
	Healthy       bool
}

// Satisfies reports whether a receipt proves every required milestone for target.
func (p *ProjectDeliveryProof) Satisfies(target string) bool {
	if target == "" {
		return true
	}
	if p == nil || p.Target != target || !p.validMetadata() || !p.Published {
		return false
	}
	switch target {
	case "publish":
		return true
	case "ci":
		return p.CIPassed
	case "install":
		return p.CIPassed && p.Installed
	case "health":
		return p.CIPassed && p.Installed && p.Healthy
	default:
		return false
	}
}

func (p ProjectDeliveryProof) validMetadata() bool {
	return (len(p.Version) == 40 || len(p.Version) == 64) && isLowerHex(p.Version) && ValidProjectDeliveryMonitor(p.ToolDigest) &&
		ValidProjectDeliveryMonitor(p.ReceiptDigest) && p.Scope.Valid() && p.ObservedAtMs > 0 && validProjectDeliveryLabel(p.RunID)
}

// SatisfiesMonitor reports whether the receipt proves target on the monitor explicitly selected by the owner.
func (p *ProjectDeliveryProof) SatisfiesMonitor(target, digest string) bool {
	if target == "" {
		return digest == ""
	}
	return p.Satisfies(target) && p.ToolDigest == digest
}

// AcceptsDeliveryProof checks both the prescribed milestone and any newer
// observation already recorded for that exact delivery.
func (p Project) AcceptsDeliveryProof(proof *ProjectDeliveryProof) bool {
	if !proof.SatisfiesMonitor(p.Delivery, p.DeliveryMonitor) {
		return false
	}
	watch := p.DeliveryWatch
	if watch == nil || p.Delivery == "" {
		return true
	}
	latest := watch.Latest.Proof
	return proof.Version != latest.Version || proof.ObservedAtMs > latest.ObservedAtMs ||
		watch.Latest.Failed == "" && *proof == latest
}

// Fresh reports whether a signed observation can support an acceptance at nowMs.
func (p *ProjectDeliveryProof) Fresh(nowMs int64) bool {
	return p != nil && nowMs > 0 && p.ObservedAtMs > 0 && p.ObservedAtMs >= nowMs-projectDeliveryMaxAgeMs &&
		p.ObservedAtMs-projectDeliveryClockSkewMs <= nowMs
}

// Description gives the durable observation in the host's voice without any command output.
func (p *ProjectDeliveryProof) Description() string {
	if p == nil || p.Target == "" || !p.Satisfies(p.Target) {
		return ""
	}
	milestones := "published"
	switch p.Target {
	case "ci":
		milestones = "published, CI passed"
	case "install":
		milestones = "published, CI passed, installed"
	case "health":
		milestones = "published, CI passed, installed, healthy"
	}
	return fmt.Sprintf("Project delivery checked by the computer: %s (%s), repository %s, ref %s, environment %s, job %s, run %s, observed at %s.",
		p.Version, milestones, p.Scope.Repository, p.Scope.Ref, p.Scope.Environment, p.Scope.Job, p.RunID, time.UnixMilli(p.ObservedAtMs).UTC().Format(time.RFC3339))
}

func (p *ProjectDeliveryProof) clone() *ProjectDeliveryProof {
	if p == nil {
		return nil
	}
	proof := *p
	return &proof
}

func sameProjectDelivery(a, b *ProjectDeliveryProof) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// RequiredProjectDelivery returns the owner's external milestone for an attempt that can verify a whole project group.
func (s State) RequiredProjectDelivery(executionRequestID string) string {
	if s.Project == nil || s.Project.Delivery == "" {
		return ""
	}
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return ""
	}
	ii := s.itemIndex(s.Attempts[ai].ItemID)
	if ii < 0 {
		return ""
	}
	it := s.Items[ii]
	g := s.Project.group(it.ParentID)
	if g < 0 {
		return ""
	}
	if flow, dev := s.development(); dev {
		if it.Role == flow.verify {
			return s.Project.Delivery
		}
	} else if len(it.After) > 0 || s.Project.Groups[g].checkOnly() {
		return s.Project.Delivery
	}
	return ""
}
