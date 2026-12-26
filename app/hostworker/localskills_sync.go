package hostworker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
)

// errSkillsNeedFull means the catalog wants the whole list of the computer's skills.
var errSkillsNeedFull = errors.New("the catalog asks for the whole list of skills")

// errSkillsScanIncomplete means the catalog wants the whole list while the scan could not see every skill folder: the whole list waits
// for a complete scan, since it would remove from the catalog every skill the scan could not verify (IMPL-085 review F09, round 4).
var errSkillsScanIncomplete = errors.New("the catalog asks for the whole list of skills, and the scan did not see every skill folder; the whole list waits for a complete scan")

// LocalSkillsSyncInterval is how often a personal computer looks for changed skills and reports them (D-195 item 11).
const LocalSkillsSyncInterval = 3 * time.Minute

// LocalSkillsSink takes one part of the report of the skills of this computer: names, descriptions, tags and fingerprints, never a
// text or a place.
type LocalSkillsSink interface {
	SyncSkills(ctx context.Context, report skillcatalogv1.ComputerReport) (skillcatalogv1.ComputerSyncResponse, error)
}

// LocalSkillsConfig configures the skills of a personal computer.
type LocalSkillsConfig struct {
	// Roots returns the skill folders of the provider accounts of this computer; it is asked before every scan, so an account added
	// later is found. The folders are only read. complete is false when finding them failed somewhere (a listing that could not be
	// read): the scan is then incomplete, and the report removes nothing it could not check (IMPL-085 review F09).
	Roots func() (roots []LocalSkillRoot, complete bool)
	// Folders returns display names and write permissions without local paths.
	Folders func() ([]skillcatalogv1.ComputerFolder, error)
	// StatePath is the file that keeps what the catalog acknowledged, so that a restart sends only the changes.
	StatePath string
	// Sink receives the reports.
	Sink LocalSkillsSink
	// Log receives the warnings; nil discards them.
	Log *slog.Logger
	// Interval is the time between two scans; zero means [LocalSkillsSyncInterval].
	Interval time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// LocalSkills finds the skills installed on a personal computer for every provider account, keeps the catalog's index of them current
// and reads one from the disk for a turn of the owner (IMPL-085, D-195 item 11). The text and the place of a skill never leave the
// computer; Breans skills read in a turn are kept here by their digest.
type LocalSkills struct {
	cfg   LocalSkillsConfig
	index localSkillIndex
	wake  chan struct{}
	// syncMu serializes full reports and lets a short refresh stop waiting at its deadline.
	syncMu chan struct{}
	cache  breansSkillCache
}

// localSkillsState is what the catalog acknowledged: its version and the fingerprint of every skill it holds.
type localSkillsState struct {
	Version int64    `json:"version"`
	Off     []string `json:"off"`
	// Skills are what the catalog acknowledged of each skill: a restart that cannot see a folder keeps them instead of removing them.
	Skills map[string]skillcatalogv1.ComputerSkill `json:"skills"`
}

// NewLocalSkills builds the skills of a computer over cfg.
func NewLocalSkills(cfg LocalSkillsConfig) *LocalSkills {
	if cfg.Interval <= 0 {
		cfg.Interval = LocalSkillsSyncInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Roots == nil {
		cfg.Roots = func() ([]LocalSkillRoot, bool) { return nil, true }
	}
	return &LocalSkills{cfg: cfg, syncMu: make(chan struct{}, 1), wake: make(chan struct{}, 1), index: localSkillIndex{skills: map[string]localSkill{}, byFile: map[string]localSkill{}}}
}

// Run scans and reports at start and every interval, and sooner when a read found a skill changed, until ctx ends.
func (s *LocalSkills) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Log.WarnContext(ctx, "the skills of this computer were not reported to the catalog; retrying later", slog.Any("error", err))
		}
		timer.Reset(s.cfg.Interval)
	}
}

// Sync scans the skill folders and reports what changed since the catalog's last acknowledgement; when the catalog asks for the whole
// list, or holds none from this computer, the whole list is sent in parts. A scan that could not see everything keeps every skill the
// catalog acknowledged and the scan did not verify, also after a restart (IMPL-085 review F09), and never sends the whole list, which
// replaces the catalog's: without an acknowledged state it adds what it found on top of an empty catalog, and otherwise waits for a
// complete scan (review F09, round 4).
func (s *LocalSkills) Sync(ctx context.Context) (err error) {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case s.syncMu <- struct{}{}:
	}
	defer func() {
		if err != nil {
			s.confirmSwitches(nil)
		}
		<-s.syncMu
	}()
	skills, complete := s.scan(ctx)
	if s.cfg.Sink == nil {
		return nil
	}
	state := s.loadState()
	report := make(map[string]skillcatalogv1.ComputerSkill, len(skills))
	for _, sk := range skills {
		report[sk.Key] = wireLocalSkill(sk)
	}
	if !complete {
		// The acknowledged skills the scan did not verify stay before any new one is admitted (IMPL-085 review F09).
		report = keepUnverified(report, state.Skills, skillcatalogv1.MaxComputerSkills)
	}
	if state.Version > 0 || !complete {
		// Without an acknowledged state the change is over version 0 and removes nothing: the catalog applies it only if it holds no
		// list from this computer, and otherwise asks for the whole list.
		err := s.sendDelta(ctx, &state, report)
		if !errors.Is(err, errSkillsNeedFull) {
			return err
		}
		if !complete {
			// The host lost its acknowledged state, or the catalog its list: the skills the scan did not reach are unknown here, and
			// the whole list would sweep them from the catalog (IMPL-085 review F09, round 4).
			return errSkillsScanIncomplete
		}
	}
	return s.sendFull(ctx, &state, report)
}

// scan refreshes the index and returns it, and whether the scan saw every skill folder whole.
func (s *LocalSkills) scan(ctx context.Context) (map[string]localSkill, bool) {
	// The scan takes the files of the last one as they are: that map is never changed in place, and a file a read found changed is
	// left out of what the scan may reuse (IMPL-085 review N02).
	s.index.mu.Lock()
	prev := s.index.byFile
	stale := make(map[string]struct{}, len(s.index.stale))
	for file := range s.index.stale {
		stale[file] = struct{}{}
	}
	s.index.mu.Unlock()
	reuse := prev
	if len(stale) > 0 {
		reuse = make(map[string]localSkill, len(prev))
		for file, sk := range prev {
			if _, ok := stale[file]; !ok {
				reuse[file] = sk
			}
		}
	}
	dirs, discovered := s.cfg.Roots()
	found, roots, complete := scanLocalSkills(dirs, reuse, s.cfg.Now)
	complete = complete && discovered
	// A stale file the scan reached was read again: reuse did not hold it.
	reread := make(map[string]bool, len(stale))
	for _, sk := range found {
		if _, ok := stale[sk.File]; ok {
			reread[sk.File] = true
		}
	}
	if !complete {
		// A scan that stopped at a bound or could not read a folder has not verified the skills it did not reach: they stay as the
		// last scan found them, before any new one, so the report removes nothing it could not check (IMPL-085 review 6, F09).
		s.cfg.Log.WarnContext(ctx, "the skill folders of this computer were not read whole; the skills not reached keep their last state", slog.Int("skills", len(found)))
		kept := make(map[string]localSkill, len(prev))
		for _, sk := range prev {
			kept[sk.Key] = sk
		}
		found = keepUnverified(found, kept, skillcatalogv1.MaxComputerSkills)
	}
	byFile := make(map[string]localSkill, len(found))
	for _, sk := range found {
		byFile[sk.File] = sk
	}
	s.index.mu.Lock()
	for file := range stale {
		// A stale file stays marked until a scan read it again, or a complete scan found it gone.
		if _, ok := byFile[file]; reread[file] || !ok && complete {
			delete(s.index.stale, file)
		}
	}
	s.index.skills, s.index.byFile, s.index.roots, s.index.complete = found, byFile, roots, complete
	s.index.mu.Unlock()
	return found, complete
}

// sortedReport returns the skills of a report ordered by key.
func sortedReport(report map[string]skillcatalogv1.ComputerSkill) []skillcatalogv1.ComputerSkill {
	out := make([]skillcatalogv1.ComputerSkill, 0, len(report))
	for _, sk := range report {
		out = append(out, sk)
	}
	slices.SortFunc(out, func(a, b skillcatalogv1.ComputerSkill) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// sendDelta reports the changes over the acknowledged state, in parts; errSkillsNeedFull means the catalog wants the whole list.
func (s *LocalSkills) sendDelta(ctx context.Context, state *localSkillsState, report map[string]skillcatalogv1.ComputerSkill) error {
	var upserts []skillcatalogv1.ComputerSkill
	var removes []string
	for _, sk := range sortedReport(report) {
		if acked, ok := state.Skills[sk.Key]; !ok || acked != sk {
			upserts = append(upserts, sk)
		}
	}
	for key := range state.Skills {
		if _, ok := report[key]; !ok {
			removes = append(removes, key)
		}
	}
	slices.Sort(removes)
	for first := true; first || len(upserts) > 0 || len(removes) > 0; first = false {
		part := skillcatalogv1.ComputerReport{Base: state.Version, Upserts: takeFront(&upserts, skillcatalogv1.MaxReportUpserts), Removes: takeFront(&removes, skillcatalogv1.MaxReportRemoves)}
		ack, err := s.send(ctx, part)
		if err != nil {
			return err
		}
		state.Version, state.Off = ack.Version, ack.Off
		for _, u := range part.Upserts {
			state.Skills[u.Key] = u
		}
		for _, key := range part.Removes {
			delete(state.Skills, key)
		}
		s.saveState(ctx, *state)
	}
	return nil
}

// sendFull reports the whole list in parts of one scan; the catalog replaces what it held from this computer when the last part arrives.
func (s *LocalSkills) sendFull(ctx context.Context, state *localSkillsState, report map[string]skillcatalogv1.ComputerSkill) error {
	scan, err := newScanID()
	if err != nil {
		return err
	}
	all := sortedReport(report)
	acked := make(map[string]skillcatalogv1.ComputerSkill, len(all))
	first := true
	for first || len(all) > 0 {
		part := skillcatalogv1.ComputerReport{ScanID: scan, Reset: first, Upserts: takeFront(&all, skillcatalogv1.MaxReportUpserts), Removes: []string{}}
		part.Done = len(all) == 0
		first = false
		ack, err := s.send(ctx, part)
		if err != nil {
			return err
		}
		for _, u := range part.Upserts {
			acked[u.Key] = u
		}
		if part.Done {
			*state = localSkillsState{Version: ack.Version, Skills: acked, Off: ack.Off}
			s.saveState(ctx, *state)
		}
	}
	return nil
}

// send sends one part and reads the catalog's answer.
func (s *LocalSkills) send(ctx context.Context, part skillcatalogv1.ComputerReport) (skillcatalogv1.ComputerSyncResponse, error) {
	part.Switches = true
	if s.cfg.Folders != nil {
		folders, err := s.cfg.Folders()
		if err != nil {
			return skillcatalogv1.ComputerSyncResponse{}, errors.New("cannot read authorized folder names")
		}
		part.Folders = folders
	}
	if part.Upserts == nil {
		part.Upserts = []skillcatalogv1.ComputerSkill{}
	}
	if part.Removes == nil {
		part.Removes = []string{}
	}
	ack, err := s.cfg.Sink.SyncSkills(ctx, part)
	if err != nil {
		return ack, fmt.Errorf("report the skills of this computer: %w", err)
	}
	switch ack.Status {
	case skillcatalogv1.SyncApplied:
		if ctx.Err() != nil {
			return ack, ctx.Err()
		}
		if part.ScanID == "" || part.Done {
			s.confirmSwitches(ack.Off)
		}
		return ack, nil
	case skillcatalogv1.SyncNeedFull:
		return ack, errSkillsNeedFull
	}
	return ack, fmt.Errorf("the catalog answered the skills report with status %q", ack.Status)
}

// loadState reads the acknowledged state; a missing or damaged file means none, and the next report is the whole list.
func (s *LocalSkills) loadState() localSkillsState {
	state := localSkillsState{Skills: map[string]skillcatalogv1.ComputerSkill{}}
	if s.cfg.StatePath == "" {
		return state
	}
	data, err := os.ReadFile(s.cfg.StatePath)
	// A state kept before the catalog's metadata was acknowledged (no skills) starts again with the whole list.
	if err != nil || json.Unmarshal(data, &state) != nil || state.Skills == nil {
		return localSkillsState{Skills: map[string]skillcatalogv1.ComputerSkill{}}
	}
	return state
}

// saveState keeps the acknowledged state; a failed write only costs a whole list on the next start.
func (s *LocalSkills) saveState(ctx context.Context, state localSkillsState) {
	if s.cfg.StatePath == "" {
		return
	}
	data, err := json.Marshal(state)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(s.cfg.StatePath), 0o700)
	}
	if err == nil {
		tmp := s.cfg.StatePath + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, s.cfg.StatePath)
		}
	}
	if err != nil {
		s.cfg.Log.WarnContext(ctx, "the state of the skills report cannot be kept; the next start sends the whole list", slog.Any("error", err))
	}
}

// nudge asks Run for a scan soon.
func (s *LocalSkills) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// wireLocalSkill is what the catalog learns of a skill.
func wireLocalSkill(sk localSkill) skillcatalogv1.ComputerSkill {
	return skillcatalogv1.ComputerSkill{Key: sk.Key, Name: sk.Name, Description: sk.Description, Digest: sk.Digest, Origin: sk.Origin}
}

// takeFront removes and returns up to n items from the front of items.
func takeFront[T any](items *[]T, n int) []T {
	k := min(n, len(*items))
	out := (*items)[:k:k]
	*items = (*items)[k:]
	return out
}

// newScanID names one full scan.
func newScanID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("name the skills scan: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
