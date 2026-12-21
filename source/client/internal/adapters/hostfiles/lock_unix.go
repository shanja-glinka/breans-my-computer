//go:build darwin || linux

package hostfiles

import "sync"

// idLocks is the per-file-id lock shared by put, open, materialize, sweep and evict. Entries live only while held or awaited.
type idLocks struct {
	mu sync.Mutex
	m  map[string]*idLock
}

type idLock struct {
	mu   sync.Mutex
	refs int
}

func (l *idLocks) acquire(id string) *idLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil {
		l.m = make(map[string]*idLock)
	}
	e := l.m[id]
	if e == nil {
		e = &idLock{}
		l.m[id] = e
	}
	e.refs++
	return e
}

func (l *idLocks) release(id string, e *idLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(l.m, id)
	}
}

// lock blocks until the id is free and returns the unlock function.
func (l *idLocks) lock(id string) func() {
	e := l.acquire(id)
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		l.release(id, e)
	}
}

// tryLock returns the unlock function, or false at once when the id is held.
func (l *idLocks) tryLock(id string) (func(), bool) {
	e := l.acquire(id)
	if !e.mu.TryLock() {
		l.release(id, e)
		return nil, false
	}
	return func() {
		e.mu.Unlock()
		l.release(id, e)
	}, true
}
