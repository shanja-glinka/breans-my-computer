package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
)

// confirmSwitches publishes a complete answer. A missing or malformed list grants no access.
func (s *LocalSkills) confirmSwitches(keys []string) {
	var off map[string]bool
	if keys != nil {
		off = make(map[string]bool, len(keys))
		for _, key := range keys {
			if !skillcatalogv1.IsComputerRef(skillcatalogv1.ComputerRefPrefix + key) {
				off = nil
				break
			}
			off[key] = true
		}
	}
	s.index.mu.Lock()
	s.index.off, s.index.confirmed = off, s.cfg.Now()
	s.index.mu.Unlock()
}

// Refresh checks the switches without scanning the owner's directories. An old answer on disk is never authority.
func (s *LocalSkills) Refresh(ctx context.Context) {
	s.refresh(ctx, false)
}

// refresh requests a new confirmation at turn boundaries and shares it briefly between calls of a turn.
func (s *LocalSkills) refresh(ctx context.Context, newTurn bool) {
	if s.cfg.Sink == nil {
		s.confirmSwitches(nil)
		return
	}
	fresh := func() bool {
		s.index.mu.Lock()
		defer s.index.mu.Unlock()
		age := s.cfg.Now().Sub(s.index.confirmed)
		return s.index.off != nil && age >= 0 && age < 20*time.Second
	}
	if !newTurn && fresh() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case <-ctx.Done():
		s.confirmSwitches(nil)
		return
	case s.syncMu <- struct{}{}:
		defer func() { <-s.syncMu }()
	}
	if !newTurn && fresh() {
		return
	}
	state := s.loadState()
	ack, err := s.send(ctx, skillcatalogv1.ComputerReport{Base: state.Version})
	if err != nil {
		s.confirmSwitches(nil)
		if errors.Is(err, errSkillsNeedFull) {
			s.nudge()
		}
		return
	}
	if state.Version != ack.Version || !slices.Equal(state.Off, ack.Off) || (state.Off == nil) != (ack.Off == nil) {
		state.Off, state.Version = ack.Off, ack.Version
		s.saveState(ctx, state)
	}
}

// enabled checks the current switch snapshot under the index lock.
func (i *localSkillIndex) enabled(key string) bool {
	return i.off != nil && !i.off[key]
}

// visibleSkill returns a skill and the scan's containment roots from the same snapshot.
func (s *LocalSkills) visibleSkill(key string) (localSkill, []string, bool) {
	s.index.mu.Lock()
	defer s.index.mu.Unlock()
	if !s.index.enabled(key) {
		return localSkill{}, nil, false
	}
	sk, ok := s.index.skills[key]
	return sk, s.index.roots, ok
}

// Visible returns the enabled entries in stable order and whether the list is ready.
func (s *LocalSkills) Visible() ([]localSkill, bool) {
	s.index.mu.Lock()
	if s.index.off == nil {
		s.index.mu.Unlock()
		return nil, false
	}
	skills := make([]localSkill, 0, len(s.index.skills))
	for key, sk := range s.index.skills {
		if s.index.enabled(key) {
			skills = append(skills, sk)
		}
	}
	ready := s.index.complete || len(s.index.skills) > 0
	s.index.mu.Unlock()
	slices.SortFunc(skills, func(a, b localSkill) int { return strings.Compare(a.Key, b.Key) })
	return skills, ready
}

// skillSetDigest identifies the exact list a dedicated process may keep between turns.
func skillSetDigest(skills []localSkill) string {
	if len(skills) == 0 {
		return ""
	}
	h := sha256.New()
	for _, sk := range skills {
		_, _ = h.Write([]byte(sk.Key + "\x00" + sk.Digest + "\x00" + sk.Origin + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// projectSkills publishes a private directory for one process. Other conversations may still be using an older set.
func (s *LocalSkills) projectSkills(ctx context.Context, root, executor string, skills []localSkill) (string, error) {
	parent := filepath.Join(root, "skills-visible")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(parent, ".building-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	for _, sk := range skills {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := s.projectSkill(tmp, executor, sk); err != nil {
			return "", err
		}
	}
	ready := filepath.Join(parent, strings.TrimPrefix(filepath.Base(tmp), ".building-"))
	if err := os.Rename(tmp, ready); err != nil {
		return "", err
	}
	return ready, nil
}

// projectSkill keeps Claude's plugin inside its pinned root. Its loader skips links that leave the plugin source.
func (s *LocalSkills) projectSkill(root, executor string, sk localSkill) error {
	if !skillcatalogv1.IsComputerRef(skillcatalogv1.ComputerRefPrefix + sk.Key) {
		return errLocalSkillGone
	}
	path := filepath.Join(root, sk.Key)
	if executor == loopExecutorCodex {
		dir, _, err := s.openSkill(sk.Key)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		return os.Symlink(dir.Name(), path)
	}
	text, _, digest, err := s.readLocal(sk.Key)
	if err != nil || digest != sk.Digest {
		return errLocalSkillGone
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	text += "\n\nSource: " + sk.Origin + " computer skill " + sk.Key + ".\n"
	return os.WriteFile(filepath.Join(path, LocalSkillFile), []byte(text), 0o600)
}
