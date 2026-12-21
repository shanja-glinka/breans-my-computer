//go:build darwin || linux

package hostfiles

import (
	"sort"
	"strings"
	"time"
)

type sweepEntry struct {
	scanEntry
	last time.Time
	work string
}

// Sweep is the housekeeping of the store, run by the host worker under the same per-id lock as every other operation. It
// removes temporary files older than TempMaxAge that no Put in progress owns, and published files that have no kernel
// record (in.Known false) older than OrphanMaxAge, counted from their publication; it never touches a locked or busy file.
// Then it meets the local limits (MaxWorkBytes per work, MaxTotalBytes in all) by evicting, least recently used first, ONLY
// files Core confirmed (in.Confirmed); when only unconfirmed files are left the result reports OverLimit and Put keeps
// refusing new files with ReasonStoreFull.
//
// Every decision about a file is taken under that file's id lock from a fresh stat, never from the listing: between the
// listing and the lock the id may have been removed and put again. The byte accounting is changed only by the removals
// themselves, never assigned from the listing, so a parallel Put or Remove is neither lost nor counted twice.
func (s *Store) Sweep(in SweepInput) (SweepResult, error) {
	var res SweepResult
	names, err := s.names()
	if err != nil {
		return res, err
	}
	for _, n := range names {
		if !strings.HasPrefix(n, tempPrefix) {
			continue
		}
		// The active set and the unlink are one step under the accounting lock: a temp file that is registered is skipped, and
		// one that is not registered cannot be the temp of a Put in progress (it registers before it creates the file).
		s.mu.Lock()
		if _, busy := s.active[n]; !busy {
			if st, err := fstatat(s.fd, n); err == nil && isRegular(&st) && in.Now.Sub(mtime(&st)) > s.cfg.TempMaxAge && unlinkat(s.fd, n) == nil {
				res.TempRemoved++
				res.FreedBytes += st.Size
			}
		}
		s.mu.Unlock()
	}
	entries, err := s.list()
	if err != nil {
		return res, err
	}
	var kept []sweepEntry
	for _, e := range entries {
		unlock, ok := s.locks.tryLock(e.id)
		if !ok {
			kept = append(kept, s.sweepEntry(e, in))
			continue
		}
		cur, still := s.freshEntry(e.id)
		switch {
		case !still:
			// Gone since the listing.
		case s.orphan(cur, in) && s.removeLocked(cur.id) == nil:
			res.OrphansRemoved++
			res.FreedBytes += cur.size
		default:
			kept = append(kept, s.sweepEntry(cur, in))
		}
		unlock()
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].last.Before(kept[j].last) })

	perWork := make(map[string]int64)
	for _, e := range kept {
		if e.work != "" {
			perWork[e.work] += e.size
		}
	}
	// evict removes one confirmed, idle file. The decision is taken under its lock from a fresh stat; it returns the bytes
	// freed (zero when the file stays).
	evict := func(e sweepEntry) int64 {
		unlock, ok := s.locks.tryLock(e.id)
		if !ok {
			return 0
		}
		defer unlock()
		cur, still := s.freshEntry(e.id)
		if !still || in.Confirmed == nil || !in.Confirmed(cur.id) || (in.Busy != nil && in.Busy(cur.id)) {
			return 0
		}
		if s.removeLocked(cur.id) != nil {
			return 0
		}
		res.Evicted++
		res.FreedBytes += cur.size
		return cur.size
	}
	gone := make(map[string]bool)
	if s.cfg.MaxWorkBytes > 0 {
		for _, e := range kept {
			if e.work != "" && perWork[e.work] > s.cfg.MaxWorkBytes {
				if freed := evict(e); freed > 0 {
					perWork[e.work] -= freed
					gone[e.id] = true
				}
			}
		}
	}
	if s.cfg.MaxTotalBytes > 0 {
		for _, e := range kept {
			if s.Used()+max(in.Reserve, 0) <= s.cfg.MaxTotalBytes {
				break
			}
			if gone[e.id] {
				continue
			}
			if freed := evict(e); freed > 0 {
				if e.work != "" {
					perWork[e.work] -= freed
				}
				gone[e.id] = true
			}
		}
	}
	res.UsedBytes = s.Used()
	res.OverLimit = (s.cfg.MaxTotalBytes > 0 && res.UsedBytes > s.cfg.MaxTotalBytes) ||
		(s.cfg.MaxWorkBytes > 0 && anyOver(perWork, s.cfg.MaxWorkBytes))
	return res, nil
}

// freshEntry reads the published file of id as it is now. The caller holds the id lock.
func (s *Store) freshEntry(id string) (scanEntry, bool) {
	st, err := fstatat(s.fd, id)
	if err != nil || !isRegular(&st) {
		return scanEntry{}, false
	}
	return scanEntry{id: id, size: st.Size, mtime: mtime(&st)}, true
}

// orphan reports a file the kernel does not know, idle, published more than OrphanMaxAge ago. The modification time of a
// published file is its publication time: Put stamps it under the id lock and nothing writes to the file afterwards.
func (s *Store) orphan(e scanEntry, in SweepInput) bool {
	return in.Known != nil && !in.Known(e.id) && in.Now.Sub(e.mtime) > s.cfg.OrphanMaxAge && (in.Busy == nil || !in.Busy(e.id))
}

func (s *Store) sweepEntry(e scanEntry, in SweepInput) sweepEntry {
	s.mu.Lock()
	last, ok := s.lastUsed[e.id]
	s.mu.Unlock()
	if !ok || last.Before(e.mtime) {
		last = e.mtime
	}
	out := sweepEntry{scanEntry: e, last: last}
	if in.WorkOf != nil {
		out.work = in.WorkOf(e.id)
	}
	return out
}

func anyOver(m map[string]int64, limit int64) bool {
	for _, v := range m {
		if v > limit {
			return true
		}
	}
	return false
}
