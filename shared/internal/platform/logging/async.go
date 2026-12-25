package logging

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
)

// maxLogRecordBytes bounds each queued record; an oversized record is dropped
// whole rather than truncated into invalid JSON. The same bound sizes a batch.
const maxLogRecordBytes = 64 << 10

// AsyncWriter copies each record into a bounded queue without waiting for the
// output. One goroutine batches records in order. Full queues, oversized records
// and incomplete sink writes are observable through Dropped. A sink error affects
// that batch; later records attempt the sink again without a sticky bufio error.
type AsyncWriter struct {
	out     io.Writer
	queue   chan []byte
	stop    chan struct{}
	done    chan struct{}
	pool    sync.Pool
	dropped atomic.Uint64
	once    sync.Once
}

// NewAsyncWriter starts the writer of out with room for capacity records.
func NewAsyncWriter(out io.Writer, capacity int) *AsyncWriter {
	a := &AsyncWriter{out: out, queue: make(chan []byte, capacity), stop: make(chan struct{}), done: make(chan struct{}), pool: sync.Pool{New: func() any { b := make([]byte, 0, 512); return &b }}}
	go a.run()
	return a
}

// Write queues a bounded copy of p; it never blocks and never fails. Oversized
// records count as dropped without allocating their copy.
func (a *AsyncWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(p) > maxLogRecordBytes {
		a.dropped.Add(1)
		return len(p), nil
	}
	select {
	case <-a.stop:
		a.dropped.Add(1)
		return len(p), nil
	default:
	}
	buf, _ := a.pool.Get().(*[]byte)
	if cap(*buf) < len(p) {
		*buf = make([]byte, len(p))
	} else {
		*buf = (*buf)[:len(p)]
	}
	copy(*buf, p)
	select {
	case a.queue <- *buf:
	default:
		a.dropped.Add(1)
		a.pool.Put(buf)
	}
	return len(p), nil
}

// Dropped counts whole records rejected at enqueue or not completely accepted
// by the sink, including a partially written record. It is not a durability ACK.
func (a *AsyncWriter) Dropped() uint64 { return a.dropped.Load() }

// Close drains queued records, waiting at most until ctx ends. An output stuck
// inside Write may outlive that wait; completion/durability is not implied.
func (a *AsyncWriter) Close(ctx context.Context) {
	a.once.Do(func() { close(a.stop) })
	select {
	case <-a.done:
	case <-ctx.Done():
	}
}

func (a *AsyncWriter) run() {
	defer close(a.done)
	batch := make([]byte, 0, maxLogRecordBytes)
	ends := make([]int, 0, 128)
	needsBoundary := false
	flush := func() {
		if len(ends) == 0 {
			return
		}
		// If a previous partial record reached the sink, terminate that invalid
		// fragment before another JSON record. Never retry a possibly written tail.
		if needsBoundary {
			n, err := a.out.Write([]byte{'\n'})
			if n == 1 {
				needsBoundary = false
			}
			if n != 1 || err != nil {
				a.dropped.Add(uint64(len(ends)))
				batch = batch[:0]
				ends = ends[:0]
				return
			}
		}
		n, err := a.out.Write(batch)
		if n < 0 || n > len(batch) {
			n = 0
		}
		if n < len(batch) || err != nil {
			delivered := 0
			for _, end := range ends {
				if end <= n {
					delivered++
				}
			}
			a.dropped.Add(uint64(len(ends) - delivered))
			needsBoundary = n > 0 && batch[n-1] != '\n'
		}
		batch = batch[:0]
		ends = ends[:0]
	}
	appendRecord := func(line []byte) {
		if len(batch)+len(line) > maxLogRecordBytes {
			flush()
		}
		batch = append(batch, line...)
		ends = append(ends, len(batch))
		line = line[:0]
		a.pool.Put(&line)
	}
	for {
		select {
		case line := <-a.queue:
			appendRecord(line)
			if len(a.queue) == 0 {
				flush()
			}
		case <-a.stop:
			for {
				select {
				case line := <-a.queue:
					appendRecord(line)
				default:
					flush()
					return
				}
			}
		}
	}
}
