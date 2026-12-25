package personalupdate

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// Status values that the updater records; the panel shows them, and the closed list keeps the panel's words stable.
const (
	StateCurrent  = "current"
	StatePending  = "pending"
	StateDeferred = "deferred"
	StateDisabled = "disabled"
	StateFailed   = "failed"
)

// Trusted returns the keys that a client trusts before it reads any new transition, and the stored transitions that
// verify. The stored chain is walked again from the keys built into the program on every call, so a stored key is
// trusted only through its own verified transition. The walk keeps the longest prefix of the stored chain that
// verifies: a transition that does not verify, and everything after it, grants nothing and is not kept. With no
// built-in key the set is empty and nothing is trusted.
func Trusted(builtin personalrelease.KeySet, stored []personalrelease.SignedTransition) (personalrelease.KeySet, []personalrelease.SignedTransition, error) {
	if len(builtin) == 0 {
		return nil, nil, nil
	}
	trusted, err := personalrelease.Walk(builtin, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrTrust, err)
	}
	// A prefix of a valid chain is valid, so the longest valid prefix is found by binary search: O(log n) walks.
	keep := 0
	lo, hi := 0, len(stored)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		t, err := personalrelease.Walk(builtin, stored[:mid])
		if err == nil {
			trusted, keep = t, mid
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return trusted, stored[:keep], nil
}

// maxTransitions bounds the reads of one chain, so that an endless feed cannot hold a check. It is far above the number
// of rotations that a computer can miss; the walk itself has no limit on the length of a chain.
const maxTransitions = 1 << 16

// Chain reads the key transitions that follow the anchors: keys/<n>.json with its signature, for n above the highest
// anchor, up to the first missing one. A transition without its signature is a trust failure.
func Chain(ctx context.Context, src Source, anchors personalrelease.KeySet) ([]personalrelease.SignedTransition, error) {
	top := 0
	for _, k := range anchors {
		top = max(top, k.N)
	}
	var chain []personalrelease.SignedTransition
	for n := top + 1; n <= top+maxTransitions; n++ {
		raw, err := readCapped(ctx, src, fmt.Sprintf("keys/%d.json", n), personalrelease.MaxTransitionBytes)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return nil, err
		}
		sig, err := readCapped(ctx, src, fmt.Sprintf("keys/%d.json.sig", n), personalrelease.MaxSignatureBytes)
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: transition %d has no signature", ErrTrust, n)
		}
		if err != nil {
			return nil, err
		}
		chain = append(chain, personalrelease.SignedTransition{Raw: raw, SigText: sig})
	}
	return chain, nil
}

// Trust reads the transitions above the anchors from the feed and walks them. It returns the trusted set after them
// and the transitions it read, which the caller stores with the verified prefix. A chain that does not verify is
// ErrTrust; a feed that cannot be read is ErrTransient.
func Trust(ctx context.Context, src Source, anchors personalrelease.KeySet) (personalrelease.KeySet, []personalrelease.SignedTransition, error) {
	chain, err := Chain(ctx, src, anchors)
	if err != nil {
		return nil, nil, err
	}
	trusted, err := personalrelease.Walk(anchors, chain)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrTrust, err)
	}
	return trusted, chain, nil
}

// Manifest reads release.json and release.json.sig from src and verifies them with the trusted set. Every failure
// here is ErrTrust, except a feed that cannot be read, which is ErrTransient. Nothing is written by this function.
func Manifest(ctx context.Context, src Source, trusted personalrelease.KeySet) (m personalrelease.Manifest, raw, sig []byte, err error) {
	raw, err = readCapped(ctx, src, "release.json", personalrelease.MaxManifestBytes)
	if err != nil {
		return personalrelease.Manifest{}, nil, nil, classifyFeed("release.json", err)
	}
	sig, err = readCapped(ctx, src, "release.json.sig", personalrelease.MaxSignatureBytes)
	if err != nil {
		return personalrelease.Manifest{}, nil, nil, classifyFeed("release.json.sig", err)
	}
	m, _, err = personalrelease.Verify(raw, sig, trusted)
	if err != nil {
		// A signature that does not match the bytes read is transient: the feed may have switched between the two
		// reads, so the next check reads both again. Only a verified manifest can reject a serial.
		if errors.Is(err, personalrelease.ErrSignature) {
			return personalrelease.Manifest{}, nil, nil, fmt.Errorf("%w: %w", ErrTransient, err)
		}
		return personalrelease.Manifest{}, nil, nil, fmt.Errorf("%w: %w", ErrTrust, err)
	}
	return m, raw, sig, nil
}

// classifyFeed maps a read failure of a manifest file: a missing file means the feed is not signed, which is a trust
// failure; a transport failure stays transient.
func classifyFeed(name string, err error) error {
	if errors.Is(err, ErrTransient) {
		return err
	}
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %s is missing from the feed", ErrTrust, name)
	}
	return fmt.Errorf("%w: %w", ErrTrust, err)
}
