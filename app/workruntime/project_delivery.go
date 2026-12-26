package workruntime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	projectDeliveryTool     = "project_delivery"
	deliverySignatureDomain = "breans.project_delivery.v1\n"
)

// ProjectDeliverySource reads owner-pinned monitor configurations and signed observations from computer-owned storage.
type ProjectDeliverySource interface {
	ReadProjectDeliveryConfig(ctx context.Context, digest string) ([]byte, error)
	ReadProjectDeliveryReceipt(ctx context.Context, digest string) ([]byte, error)
}

type deliveryMonitor struct {
	work.ProjectDeliveryScope
	Version   int    `json:"version"`
	Milestone string `json:"milestone"`
	PublicKey []byte `json:"public_key"`
}

type deliveryEnvelope struct {
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

type deliveryObservation struct {
	work.ProjectDeliveryScope
	Monitor      string `json:"monitor"`
	Version      string `json:"version"`
	ObservedAtMs int64  `json:"observed_at_ms"`
	RunID        string `json:"run_id"`
	Published    *bool  `json:"published"`
	CIPassed     *bool  `json:"ci_passed"`
	Installed    *bool  `json:"installed"`
	Healthy      *bool  `json:"healthy"`
}

func deliveryRefusal(reason string) *checkVerdict {
	return &checkVerdict{Refuse: true, Message: "Project delivery is unconfirmed: " + reason +
		". Correct the reported condition and prepare again with a new request_id, or submit evidence [\"blocked\",\"cause and next safe action\"]."}
}

func deliveryRunSettled(run ToolRun) bool {
	return !run.TimedOut && !run.Truncated && !run.Leftover && !run.StopFailed && !run.StopUnproven
}

// proveDelivery observes the signed source on the exact Git checkout pinned for the verifier.
func (c *ResultChecks) proveDelivery(ctx context.Context, binding workskillv1.Binding, monitor, target string) (proof *work.ProjectDeliveryProof, reason string) {
	if c == nil || c.workspace == nil || c.delivery == nil || c.clock == nil {
		return nil, "the computer has no configured delivery observer"
	}
	before, err := c.workspace.projectVerifierVersion(ctx, binding)
	if err != nil || before.Commit == "" || before.Digest == "" {
		return nil, "the verifier has no current clean integrated commit"
	}
	proof, reason = c.readDelivery(ctx, monitor, target, before.Commit)
	if proof == nil {
		return nil, reason
	}
	after, err := c.workspace.projectVerifierVersion(ctx, binding)
	if err != nil || before.Commit != after.Commit || before.Digest != after.Digest || before.Box != after.Box || before.Generation != after.Generation {
		return nil, "the integrated checkout changed during delivery verification"
	}
	return proof, ""
}

// RecheckProjectDelivery re-reads the currently approved monitor for a staged or completed verifier receipt.
// The caller supplies the version fixed from the current Work tree outside the store transaction.
func (c *ResultChecks) RecheckProjectDelivery(ctx context.Context, ref workskillv1.AttemptRef, commit string) *work.ProjectDeliveryObservation {
	if c == nil || c.workspace == nil || c.workspace.attempts == nil || c.delivery == nil || c.clock == nil || commit == "" {
		return nil
	}
	st, meta, err := c.workspace.readProjectSession(ctx, ref)
	if err != nil || st.Trial.Active() || st.Project == nil || st.Project.Delivery == "" {
		return nil
	}
	var prior *work.ProjectDeliveryProof
	if meta.Pending != nil {
		prior = meta.Pending.Delivery
	}
	if prior == nil {
		for _, attempt := range st.Attempts {
			if attempt.ExecutionRequestID == ref.ExecutionRequestID && attempt.Result != nil {
				prior = attempt.Result.Delivery
				break
			}
		}
	}
	if !prior.SatisfiesMonitor(st.Project.Delivery, st.Project.DeliveryMonitor) || prior.Version != commit {
		return nil
	}
	observation, _ := c.readDeliveryObservation(ctx, st.Project.DeliveryMonitor, st.Project.Delivery, commit)
	if observation == nil || observation.Proof.ObservedAtMs < prior.ObservedAtMs ||
		observation.Failed == "" && !st.Project.AcceptsDeliveryProof(&observation.Proof) {
		return nil
	}
	return observation
}

func (c *ResultChecks) readDelivery(ctx context.Context, digest, target, commit string) (proof *work.ProjectDeliveryProof, reason string) {
	observation, reason := c.readDeliveryObservation(ctx, digest, target, commit)
	if observation == nil || observation.Failed != "" {
		return nil, reason
	}
	return &observation.Proof, ""
}

func (c *ResultChecks) readDeliveryObservation(ctx context.Context, digest, target, commit string) (verified *work.ProjectDeliveryObservation, reason string) {
	if !work.ValidProjectDeliveryMonitor(digest) {
		return nil, "the owner has not pinned a delivery monitor"
	}
	config, err := c.delivery.ReadProjectDeliveryConfig(ctx, digest)
	if err != nil {
		return nil, "the pinned delivery monitor configuration is unavailable"
	}
	var monitor deliveryMonitor
	if digest != deliveryDigest(config) || !decodeDeliveryJSON(config, &monitor) || monitor.Version != 1 ||
		monitor.Milestone != target || len(monitor.PublicKey) != ed25519.PublicKeySize || !monitor.Valid() {
		return nil, "the installed monitor configuration does not match the owner's pin and milestone"
	}
	observation, err := c.delivery.ReadProjectDeliveryReceipt(ctx, digest)
	if err != nil {
		return nil, "the signed delivery observation is unavailable"
	}
	return verifyDeliveryObservation(observation, monitor, digest, commit, c.clock.Now().UnixMilli())
}

func verifyDeliveryObservation(raw []byte, monitor deliveryMonitor, digest, commit string, nowMs int64) (verified *work.ProjectDeliveryObservation, reason string) {
	var envelope deliveryEnvelope
	if !decodeDeliveryJSON(raw, &envelope) || len(envelope.Signature) != ed25519.SignatureSize || len(monitor.PublicKey) != ed25519.PublicKeySize ||
		!ed25519.Verify(monitor.PublicKey, append([]byte(deliverySignatureDomain), envelope.Payload...), envelope.Signature) {
		return nil, "the delivery observation does not have the pinned source's valid signature"
	}
	var observation deliveryObservation
	if !decodeDeliveryJSON(envelope.Payload, &observation) {
		return nil, "the pinned source signed a malformed delivery observation"
	}
	if observation.Monitor != digest || observation.ProjectDeliveryScope != monitor.ProjectDeliveryScope {
		return nil, "the signed observation names a different monitor or delivery destination"
	}
	if observation.Version != commit {
		return nil, "the signed observation names a different commit than the integrated checkout"
	}
	result := &work.ProjectDeliveryObservation{Proof: work.ProjectDeliveryProof{
		Target: monitor.Milestone, Version: commit, ToolDigest: digest, ReceiptDigest: deliveryDigest(envelope.Payload),
		Scope: observation.ProjectDeliveryScope, ObservedAtMs: observation.ObservedAtMs, RunID: observation.RunID,
	}}
	p := &result.Proof
	if !p.Fresh(nowMs) {
		return nil, "the signed delivery observation is stale or its timestamp is in the future"
	}
	for _, milestone := range [...]struct {
		name, failed, unknown string
		observed              *bool
		confirmed             *bool
	}{
		{"publish", "the integrated commit is unpublished", "publication of the integrated commit is unconfirmed", observation.Published, &p.Published},
		{"ci", "CI failed for the published commit", "CI success for the published commit is unconfirmed", observation.CIPassed, &p.CIPassed},
		{"install", "the verified commit is not installed", "installation of the verified commit is unconfirmed", observation.Installed, &p.Installed},
		{"health", "the installed commit is unhealthy", "runtime health of the installed commit is unconfirmed", observation.Healthy, &p.Healthy},
	} {
		if milestone.observed == nil {
			return nil, milestone.unknown
		}
		if !*milestone.observed {
			result.Failed = milestone.name
			if !result.Valid(monitor.Milestone, digest, nowMs) {
				return nil, "the delivery observation has invalid metadata"
			}
			return result, milestone.failed
		}
		*milestone.confirmed = true
		if milestone.name == monitor.Milestone {
			if !p.SatisfiesMonitor(p.Target, digest) {
				return nil, "the delivery observation has invalid metadata"
			}
			return result, ""
		}
	}
	return nil, "the requested delivery milestone is unknown"
}

// observeProjectDelivery reads only the ordinary files of the explicitly
// pinned local monitor. It does not open a Git workspace for duplicate or
// inconclusive receipts.
func (c *ResultChecks) observeProjectDelivery(ctx context.Context, st work.State, nowMs int64, reporting bool) *work.ProjectDeliveryCheck {
	if st.Trial.Active() || c == nil || c.delivery == nil || c.workspace == nil || c.clock == nil {
		return nil
	}
	basis, ok := st.ProjectDeliveryBasis()
	if !ok {
		return nil
	}
	observation, _ := c.readDeliveryObservation(ctx, st.Project.DeliveryMonitor, st.Project.Delivery, basis.Proof.Version)
	if observation == nil {
		return nil
	}
	check := work.ProjectDeliveryCheck{Basis: basis, Observation: *observation}
	if reporting && !st.ProjectDeliveryReviewCurrent(check, nowMs) || !reporting && !st.ProjectDeliveryChanged(check, nowMs) {
		return nil
	}
	version := c.workspace.projectWatchedVersion(ctx, st, basis)
	if version.Commit != basis.Proof.Version || version.Commit+":"+version.Digest != basis.Revision {
		return nil
	}
	return &check
}

func deliveryDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// decodeDeliveryJSON accepts a single bounded, flat JSON object, with exact field names and no duplicates or nulls.
func decodeDeliveryJSON(raw []byte, dst any) bool {
	if len(raw) > 8192 {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] || name != strings.ToLower(name) {
			return false
		}
		seen[name] = true
		value, err := d.Token()
		if _, nested := value.(json.Delim); err != nil || value == nil || nested {
			return false
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') || !errors.Is(d.Decode(new(any)), io.EOF) {
		return false
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil
}
