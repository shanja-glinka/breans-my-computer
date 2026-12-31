package claudesession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// eventBuffer is the capacity of the Events channel; the queue behind it is not bounded.
	eventBuffer = 256
	// readHeaderTimeout bounds the header of one MCP request.
	readHeaderTimeout = 5 * time.Second
	// maxIDLen bounds a thread id; ids are UUIDs.
	maxIDLen = 128
)

// server is one live Claude Code server: the threads, the loopback MCP listener that serves their dynamic tools, and the event
// queue all threads share. It implements [ports.AgentServer]; every method is safe for concurrent use.
type server struct {
	sessions         ports.SessionRunner
	grace            time.Duration
	resumeWindow     time.Duration
	toolWait         time.Duration
	beforeSpawn      func(context.Context) error
	beforeHandsSpawn func(context.Context) error
	ids              coreports.IDGenerator
	clock            coreports.Clock
	bin              string
	executable       ports.Binary
	settings         []string
	env              []string
	dir              string
	principal        string
	loginBind        string
	journals         []string
	launcherTurn     string
	toolCalls        func(ctx context.Context, call ports.ToolCall) ports.ToolResult
	nativeCalls      func(context.Context, ports.NativeCall) ports.NativeVerdict
	skillRoots       []string
	treesMu          sync.Mutex
	trees            []sessionTree
	treesEnding      atomic.Bool

	privDir  string
	token    string
	listener net.Listener
	httpSrv  *http.Server

	// mu guards threads and closed. Methods hold it briefly and never wait for a process while they hold it.
	mu      sync.Mutex
	threads map[string]*thread
	closed  bool
	// spawned is set once a process was started: the unit of an isolated server is spent then.
	spawned bool

	queue  eventQueue
	events chan ports.AgentEvent

	// stop cancels process startup and dynamic tool calls when the server closes. procs counts starts through reap and reader
	// drain, tools counts running dynamic tool calls.
	stop       context.Context
	stopCancel context.CancelFunc
	procs      sync.WaitGroup
	tools      sync.WaitGroup

	done       chan struct{}
	pumpDone   chan struct{}
	listenDone chan struct{}
	abort      chan struct{}
	closeOnce  sync.Once
	closeErr   error
}

var _ ports.AgentServer = (*server)(nil)

// newServer starts the MCP listener and the event pump of a server over ln; the token guards the listener.
func newServer(cfg Config, spec ports.AgentServerSpec, privDir string, ln net.Listener, token string) *server {
	stop, stopCancel := context.WithCancel(context.Background())
	s := &server{
		sessions:         cfg.Sessions,
		grace:            cfg.Grace,
		resumeWindow:     cfg.ResumeWindow,
		toolWait:         cfg.ToolWait,
		beforeSpawn:      cfg.BeforeSpawn,
		beforeHandsSpawn: cfg.BeforeHandsSpawn,
		ids:              cfg.IDs,
		clock:            cfg.Clock,
		bin:              spec.Bin,
		executable:       spec.Executable,
		settings:         slices.Clone(spec.Settings),
		env:              slices.Clone(spec.Env),
		dir:              spec.Dir,
		principal:        spec.Principal,
		loginBind:        spec.LoginBind, journals: slices.Clone(spec.Journals), launcherTurn: spec.LauncherTurn,
		toolCalls:   spec.ToolCalls,
		nativeCalls: spec.NativeCalls,
		skillRoots:  slices.Clone(spec.SkillRoots),
		privDir:     privDir,
		token:       token,
		listener:    ln,
		threads:     make(map[string]*thread),
		events:      make(chan ports.AgentEvent, eventBuffer),
		stop:        stop,
		stopCancel:  stopCancel,
		done:        make(chan struct{}),
		pumpDone:    make(chan struct{}),
		listenDone:  make(chan struct{}),
		abort:       make(chan struct{}),
	}
	s.queue.wake = make(chan struct{}, 1)
	s.httpSrv = &http.Server{Handler: http.HandlerFunc(s.serveMCP), ReadHeaderTimeout: readHeaderTimeout}
	go func() {
		defer close(s.listenDone)
		_ = s.httpSrv.Serve(ln)
	}()
	go s.pump()
	return s
}

// Events delivers the events of all threads, in the order the server read them. It is closed when Close ran.
func (s *server) Events() <-chan ports.AgentEvent {
	return s.events
}

// Done is closed when Close has ended every process and the listener.
func (s *server) Done() <-chan struct{} {
	return s.done
}

// Close ends every process (their kill, then their exit), the MCP listener and the running dynamic tool calls, waits for all of
// them, and removes the private directory with the files of the threads. Methods called after it return [ports.ErrServerExited].
func (s *server) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		threads := make([]*thread, 0, len(s.threads))
		for _, t := range s.threads {
			threads = append(threads, t)
		}
		s.mu.Unlock()
		close(s.abort)
		s.stopCancel()
		var errs []error
		if err := s.httpSrv.Close(); err != nil {
			errs = append(errs, errors.New("claude MCP listener close"))
		}
		<-s.listenDone
		for _, t := range threads {
			t.kill()
		}
		s.procs.Wait()
		s.tools.Wait()
		s.queue.close()
		<-s.pumpDone
		if err := os.RemoveAll(s.privDir); err != nil {
			errs = append(errs, errors.New("claude session directory removal"))
		}
		s.closeErr = errors.Join(errs...)
		close(s.done)
	})
	return s.closeErr
}

// open refuses the calls of a closed server.
func (s *server) open() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ports.ErrServerExited
	}
	return nil
}

// lookup returns the thread of id; [ports.ErrThreadNotFound] when the server does not hold it.
func (s *server) lookup(id string) (*thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ports.ErrServerExited
	}
	t, ok := s.threads[id]
	if !ok {
		return nil, fmt.Errorf("%w: claude thread", ports.ErrThreadNotFound)
	}
	return t, nil
}

func (s *server) hasSpawned() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spawned
}

// find returns the thread of id, or nil when the server does not hold it.
func (s *server) find(id string) *thread {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threads[id]
}

// lockThread returns a thread with its spawn gate held, creating it if needed. A concurrent failed creator may have removed
// the thread while we waited; in that case retry against the map rather than using the removed thread's files.
func (s *server) lockThread(ctx context.Context, id string) (*thread, bool, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, false, ports.ErrServerExited
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, false, err
		}
		t := s.threads[id]
		if t == nil {
			t, err := s.createThread(id)
			s.mu.Unlock()
			return t, err == nil, err
		}
		s.mu.Unlock()
		if err := t.lockSpawn(ctx, s.stop); err != nil {
			return nil, false, err
		}
		if s.find(id) == t {
			return t, false, nil
		}
		t.unlockSpawn()
	}
}

// createThread registers a new thread with its spawn gate already held. The caller holds s.mu and has validated id.
func (s *server) createThread(id string) (*thread, error) {
	raw, err := s.mcpConfig(id, s.token)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(s.privDir, "mcp-"+id+".json")
	if err := writeSecret(path, raw); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	t := newThread(id, path)
	t.spawning <- struct{}{}
	s.threads[id] = t
	return t, nil
}

// removeThread forgets a deleted thread or an unsuccessful new one. Its process has been reaped and the caller holds its spawn gate.
func (s *server) removeThread(t *thread) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.threads[t.id] == t {
		_ = os.Remove(t.configPath)
		_ = os.Remove(s.promptPath(t.id))
		_ = os.Remove(filepath.Join(s.privDir, "hands-"+t.id+".json"))
		_ = os.RemoveAll(s.handsPluginPath(t.id))
		delete(s.threads, t.id)
	}
}

func (s *server) promptPath(id string) string { return filepath.Join(s.privDir, "system-"+id+".txt") }

// mcpConfig is the MCP configuration file of one thread: the listener's URL for the thread's path and the bearer token.
func (s *server) mcpConfig(id, bearer string) ([]byte, error) {
	url := "http://" + s.listener.Addr().String() + threadPathPrefix + id
	cfg := map[string]any{
		"mcpServers": map[string]any{
			mcpServerName: map[string]any{
				"type":    "http",
				"url":     url,
				"headers": map[string]string{"Authorization": "Bearer " + bearer},
			},
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.New("claude MCP config is not encodable")
	}
	return raw, nil
}

// emit queues one event; it never blocks, so a slow consumer of Events cannot stop a reader.
func (s *server) emit(ev ports.AgentEvent) {
	ev.At = s.clock.Now()
	s.queue.push(ev)
}

// eventQueue holds the events the readers produced and the pump has not delivered yet, in order.
type eventQueue struct {
	mu     sync.Mutex
	items  []ports.AgentEvent
	closed bool
	wake   chan struct{}
}

// push appends one event to the queue.
func (q *eventQueue) push(ev ports.AgentEvent) {
	q.mu.Lock()
	q.items = append(q.items, ev)
	q.mu.Unlock()
	q.signal()
}

// close marks the queue as ended; the pump delivers what is left and then stops.
func (q *eventQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

// signal wakes the pump; one pending wake-up is enough, since the pump checks the queue again.
func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// pump delivers the queued events to Events in order and closes Events once the queue is closed and empty. Close stops it
// early through abort, so an event nobody reads never keeps the goroutine alive.
func (s *server) pump() {
	defer close(s.pumpDone)
	defer close(s.events)
	for {
		s.queue.mu.Lock()
		if len(s.queue.items) == 0 {
			closed := s.queue.closed
			s.queue.mu.Unlock()
			if closed {
				return
			}
			<-s.queue.wake
			continue
		}
		ev := s.queue.items[0]
		s.queue.items[0] = ports.AgentEvent{}
		s.queue.items = s.queue.items[1:]
		s.queue.mu.Unlock()
		select {
		case s.events <- ev:
		case <-s.abort:
			return
		}
	}
}

// requireIDs reports an empty id, which no call may carry.
func requireIDs(ids ...string) error {
	if slices.Contains(ids, "") {
		return errors.New("claude session: empty id")
	}
	return nil
}

// asciiAlnum reports whether c is an ASCII letter or digit.
func asciiAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// safeID reports whether id may name a thread in a file path: letters, digits and hyphens, at most maxIDLen bytes.
func safeID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !asciiAlnum(c) && c != '-' {
			return false
		}
	}
	return true
}
