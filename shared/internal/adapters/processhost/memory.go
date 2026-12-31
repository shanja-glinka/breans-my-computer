package processhost

import (
	"context"
	"errors"
	"time"
)

// maxAccountingFailures is how many process samples in a row may fail before the watchdog stops the turn.
const maxAccountingFailures = 25

// ErrMemoryLimit reports a process tree exceeding the configured RSS guard.
var ErrMemoryLimit error = memoryLimitError{}

type memoryLimitError struct{}

// Error describes the guard without the command.
func (memoryLimitError) Error() string { return "SDK process tree exceeded RSS limit" }

// MemoryLimit lets the host worker tell this end of a turn without importing the adapter.
func (memoryLimitError) MemoryLimit() bool { return true }

// watchMemory samples aggregate RSS across the process group and descendants.
// This is a fail-closed watchdog, not a kernel hard limit: allocation may briefly
// exceed the budget between samples. Deployment cgroups remain the hard boundary.
func watchMemory(ctx context.Context, tree *processTree, limitKB int, cancel context.CancelFunc) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	failures := 0
	for {
		// It counts failures and stops the turn when it is blind for too long.
		processes, err := snapshotWithin(ctx, glance)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			// One slow or failed ps under load (several CLIs starting at once) is not a lost accounting: the watchdog
			// stays fail-closed only when the samples keep failing (maxAccountingFailures in a row, about 5 s).
			failures++
			if failures >= maxAccountingFailures {
				cancel()
				return errors.New("SDK memory accounting unavailable")
			}
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
			continue
		}
		failures = 0
		var rss int64
		for _, p := range tree.observe(processes) {
			rss += p.rss
		}
		if limitKB > 0 && rss > int64(limitKB) {
			cancel()
			return ErrMemoryLimit
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type processSample struct {
	pid, parent, group int
	rss                int64
	start              string
	command            string
}

func treeRSS(raw []byte, group int) int64 {
	tree := &processTree{group: group}
	var total int64
	for _, p := range tree.observe(parseProcesses(raw)) {
		total += p.rss
	}
	return total
}
