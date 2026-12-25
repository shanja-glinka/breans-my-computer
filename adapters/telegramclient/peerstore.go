package telegramclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// peersAAD binds the sealed peer cache to its purpose, so a sealed value of another file does not open here.
	peersAAD = "breans-telegram-peers-v1"
	// peersFile is the sealed peer cache under the telegram folder.
	peersFile = "peers.sealed"
	// peersVersion is the layout of the plain peer cache.
	peersVersion = 1
	// maxPeersBytes caps the peer cache read; a cache of many thousands of chats is far below it.
	maxPeersBytes = 8 << 20
	// peerSaveDelay is how long a change waits before the cache is saved, so a burst of changes writes once.
	peerSaveDelay = 2 * time.Second
)

// peerFile is the plain form of the peer cache.
type peerFile struct {
	Version int
	Peers   []peerRecord
}

// peerRecord is one peer of the cache. Input says whether an input form is known; Access is its access hash
// (a basic chat has none).
type peerRecord struct {
	Ref      string
	Kind     string
	Title    string
	Username string
	Input    bool
	Access   int64
}

// peerStore keeps the peer cache in one sealed file under the telegram folder. A change schedules a save after
// delay; flush and clear act at once.
type peerStore struct {
	dir    string
	path   string
	sealer Sealer
	log    *slog.Logger
	cache  *peerCache
	delay  time.Duration

	saveMu sync.Mutex // serializes writes and removal

	mu    sync.Mutex // guards dirty and timer
	dirty bool
	timer *time.Timer
}

// newPeerStore ties a cache to its file. The cache reports each change to the store.
func newPeerStore(dir string, sealer Sealer, log *slog.Logger, cache *peerCache, delay time.Duration) *peerStore {
	s := &peerStore{dir: dir, path: filepath.Join(dir, peersFile), sealer: sealer, log: log, cache: cache, delay: delay}
	cache.changed = s.touch
	return s
}

// load reads the saved cache. A missing file leaves the cache empty; an unreadable or tampered one is logged and
// ignored, and the next save replaces it.
func (s *peerStore) load(ctx context.Context) {
	sealed, err := readPrivateFile(s.path, maxPeersBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		s.log.ErrorContext(ctx, "telegram peer cache is unreadable; starting without it", slog.Any("error", err))
		return
	}
	plain, err := s.sealer.Open(sealed, []byte(peersAAD))
	if err != nil {
		s.log.ErrorContext(ctx, "telegram peer cache cannot be opened; starting without it", slog.Any("error", err))
		return
	}
	var f peerFile
	if err := json.Unmarshal(plain, &f); err != nil || f.Version != peersVersion {
		s.log.ErrorContext(ctx, "telegram peer cache has an unknown layout; starting without it")
		return
	}
	s.cache.restore(f.Peers)
}

// touch records a change and arms the save timer when none is armed.
func (s *peerStore) touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty = true
	if s.timer == nil {
		s.timer = time.AfterFunc(s.delay, s.saveLater)
	}
}

// saveLater is the timer callback. A failed save is retried by the next change or by Close.
func (s *peerStore) saveLater() {
	s.mu.Lock()
	s.timer = nil
	s.mu.Unlock()
	if err := s.flush(); err != nil {
		s.log.ErrorContext(context.Background(), "telegram peer cache was not saved", slog.Any("error", err))
	}
}

// flush writes the cache when it changed since the last write.
func (s *peerStore) flush() error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	s.dirty = false
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	if err := s.write(); err != nil {
		s.touch()
		return err
	}
	return nil
}

// write seals a snapshot of the cache and replaces the file atomically.
func (s *peerStore) write() error {
	data, err := json.Marshal(peerFile{Version: peersVersion, Peers: s.cache.snapshot()})
	if err != nil {
		return fmt.Errorf("encode telegram peer cache: %w", err)
	}
	sealed, err := s.sealer.Seal(data, []byte(peersAAD))
	if err != nil {
		return fmt.Errorf("seal telegram peer cache: %w", err)
	}
	return writeAtomic(s.dir, s.path, sealed)
}

// clear forgets the cache and removes its file, as Logout does.
func (s *peerStore) clear() error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	s.dirty = false
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	s.cache.reset()
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// snapshot returns every known peer sorted by reference, with whether its input form is known.
func (p *peerCache) snapshot() []peerRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	refs := slices.Sorted(maps.Keys(p.meta))
	out := make([]peerRecord, 0, len(refs))
	for _, ref := range refs {
		peer := p.meta[ref]
		rec := peerRecord{Ref: ref, Kind: string(peer.Kind), Title: peer.Title, Username: peer.Username}
		if in, ok := p.inputs[ref]; ok {
			rec.Input = true
			rec.Access = accessOf(in)
		}
		out = append(out, rec)
	}
	return out
}

// restore loads saved records into the cache. A record whose reference or kind is not valid is skipped. Loading
// is not a change, so it does not schedule a save.
func (p *peerCache) restore(recs []peerRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, rec := range recs {
		pr, err := parsePeerRef(rec.Ref)
		if err != nil || pr.canonical() != rec.Ref {
			continue
		}
		kind := orchestration.TelegramPeerKind(rec.Kind)
		switch kind {
		case orchestration.TelegramPeerUser, orchestration.TelegramPeerGroup, orchestration.TelegramPeerChannel:
		default:
			continue
		}
		p.meta[rec.Ref] = orchestration.TelegramPeer{Ref: rec.Ref, Kind: kind, ID: pr.id, Title: rec.Title, Username: rec.Username}
		if rec.Username != "" {
			p.byName[strings.ToLower(rec.Username)] = rec.Ref
		}
		if in := inputFor(pr, rec.Access); rec.Input && in != nil {
			p.inputs[rec.Ref] = in
		}
	}
}

// reset forgets every peer. It is not a change.
func (p *peerCache) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inputs = map[string]tg.InputPeerClass{}
	p.meta = map[string]orchestration.TelegramPeer{}
	p.byName = map[string]string{}
}

// accessOf returns the access hash of an input form; a basic chat has none.
func accessOf(in tg.InputPeerClass) int64 {
	switch v := in.(type) {
	case *tg.InputPeerUser:
		return v.AccessHash
	case *tg.InputPeerChannel:
		return v.AccessHash
	}
	return 0
}

// inputFor builds the input form of a parsed reference from its access hash.
func inputFor(pr peerRef, access int64) tg.InputPeerClass {
	switch pr.kind {
	case refUser:
		return &tg.InputPeerUser{UserID: pr.id, AccessHash: access}
	case refChannel:
		return &tg.InputPeerChannel{ChannelID: pr.id, AccessHash: access}
	case refChat:
		return &tg.InputPeerChat{ChatID: pr.id}
	}
	return nil
}
