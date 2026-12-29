package redact

import (
	"bytes"
	"crypto/sha256"
	"hash/maphash"
	"io"
	"slices"
	"sync"
)

// Index checks later messages, files and receipts without retaining the plaintext
// or reversible encodings of the variables used by the running program.
type Index struct {
	mu      sync.RWMutex
	seed    maphash.Seed
	heads   map[uint64][]fingerprint
	longest int
}

type fingerprint struct {
	size   int
	digest [sha256.Size]byte
}

const prefixBytes = 8

// Add records only fingerprints. A rotation must not make an older pending reply safe to send.
func (x *Index) Add(values map[string]string) {
	mask := New(values)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.heads == nil {
		x.heads = make(map[uint64][]fingerprint)
		x.seed = maphash.MakeSeed()
	}
	for _, form := range mask.forms {
		if len(form) < prefixBytes {
			continue
		}
		key := maphash.String(x.seed, form[:prefixBytes])
		fp := fingerprint{len(form), sha256.Sum256([]byte(form))}
		if !slices.Contains(x.heads[key], fp) {
			x.heads[key] = append(x.heads[key], fp)
			x.longest = max(x.longest, len(form))
		}
	}
}

// Contains checks exact matches of previously used values and their encoded forms.
func (x *Index) Contains(raw []byte) bool {
	if x == nil {
		return false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.heads) != 0 && (x.contains(raw) || scanTokens(raw, x.longest, x.contains, nil))
}

func (x *Index) contains(raw []byte) bool {
	if len(x.heads) == 0 {
		return false
	}
	for len(raw) >= prefixBytes {
		for _, fp := range x.heads[maphash.Bytes(x.seed, raw[:prefixBytes])] {
			if len(raw) >= fp.size && sha256.Sum256(raw[:fp.size]) == fp.digest {
				return true
			}
		}
		raw = raw[1:]
	}
	return false
}

// Unsafe reports a match or a failed scan. The caller rewinds before delivery.
func (x *Index) Unsafe(r io.Reader) bool {
	if x == nil {
		return false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	if len(x.heads) == 0 {
		return false
	}
	buf := make([]byte, x.longest+64*1024)
	kept := 0
	scan := newTokenScan(x.longest, x.contains, nil)
	for {
		n, err := r.Read(buf[kept:])
		total := n + kept
		if scan.feed(buf[kept:total]) {
			return true
		}
		if err != nil {
			return err != io.EOF || scan.finish() || x.contains(buf[:total])
		}
		if n == 0 {
			return true
		}
		if total < len(buf) {
			kept = total
			continue
		}
		if x.contains(buf[:total]) {
			return true
		}
		kept = x.longest - 1
		copy(buf, buf[total-kept:total])
	}
}

// LogWriter drops complete structured log records containing a protected value.
type LogWriter struct {
	Out   io.Writer
	Index *Index
}

// Write removes only matching records from the logger's batch.
func (w LogWriter) Write(raw []byte) (int, error) {
	if !w.Index.Contains(raw) {
		return w.Out.Write(raw)
	}
	// Do not split a wrapped credential into seemingly safe records.
	matches := w.Index.encodedSpans(raw)
	written := 0
	for line := range bytes.Lines(raw) {
		for len(matches) > 0 && matches[0].end <= written {
			matches = matches[1:]
		}
		if (len(matches) == 0 || matches[0].start >= written+len(line)) && !w.Index.Contains(line) {
			n, err := w.Out.Write(line)
			if err != nil {
				return written + n, err
			}
			if n != len(line) {
				return written + n, io.ErrShortWrite
			}
		}
		written += len(line)
	}
	return written, nil
}

// Active reports whether any protected command has run in this process.
func (x *Index) Active() bool {
	if x == nil {
		return false
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.heads) != 0
}

func (x *Index) encodedSpans(raw []byte) []span {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var spans []span
	if scanTokens(raw, x.longest, x.contains, func(token span) bool {
		spans = append(spans, token)
		return len(spans) > maxSpans
	}) {
		return []span{{0, len(raw)}}
	}
	return spans
}
