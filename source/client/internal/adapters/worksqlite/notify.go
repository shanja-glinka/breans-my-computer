package worksqlite

import "database/sql"

type workChange uint8

const (
	noWorkChange workChange = iota
	journalChange
	baselineChange
	deliveryChange
)

// Changes returns a channel that receives a value after a commit that wrote the journal or the outbox of a work (IMPL-083 phase 2,
// design D9). The push, the delivery and the scheduling wait on it beside their tickers, so a command applied locally reaches
// the executor at once. Each call returns a new channel with room for one value: a consumer calls it once, and a burst of
// commits wakes it once.
func (s *Store) Changes() <-chan struct{} {
	ch := make(chan struct{}, 1)
	s.subMu.Lock()
	s.subs = append(s.subs, ch)
	s.subMu.Unlock()
	return ch
}

// PushChanges returns a separate wake channel for journal pushes. A baseline is written and sent by the push itself.
func (s *Store) PushChanges() <-chan struct{} {
	ch := make(chan struct{}, 1)
	s.subMu.Lock()
	s.pushSubs = append(s.pushSubs, ch)
	s.subMu.Unlock()
	return ch
}

func (s *Store) commitWork(tx *sql.Tx, change workChange) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	if change == noWorkChange {
		return nil
	}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	wakeWorkConsumers(s.subs)
	if change == journalChange {
		wakeWorkConsumers(s.pushSubs)
	}
	return nil
}

// WakePushes wakes the journal pushes after a change that is not a journal commit, such as the registration of a creation memo.
func (s *Store) WakePushes() {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	wakeWorkConsumers(s.pushSubs)
}

func wakeWorkConsumers(subs []chan struct{}) {
	for _, ch := range subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
