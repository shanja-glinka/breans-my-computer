package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// MaxRequestBytes bounds the body of one request. A larger body is refused with
// [workv1.CodeRequestTooLarge].
const MaxRequestBytes = 64 << 10

// maxNativeImageRequestBytes also bounds the base64 JPEG on a native completion.
const maxNativeImageRequestBytes = 3 << 20

// MaxResponseBytes bounds the answer a [Client] reads. The server never writes a larger answer: it writes an
// internal error instead, so the bound of the page sizes holds for every answer.
const MaxResponseBytes = 8 << 20

// probeTimeout bounds the dial that tells a live socket from a stale one.
const probeTimeout = 200 * time.Millisecond

// ErrInsecureDir reports a socket directory that other users can read, write or enter.
var ErrInsecureDir = errors.New("workapi: socket directory is accessible to other users")

// ErrSocketInUse reports a socket path that a live server still answers on.
var ErrSocketInUse = errors.New("workapi: another work core answers on the socket")

// ErrNotSocket reports a file at the socket path that is not a socket, which is never removed.
var ErrNotSocket = errors.New("workapi: the path is not a socket and is not removed")

// Commands applies one command of a work. The command use case of package workruntime implements it.
type Commands interface {
	Execute(ctx context.Context, req workruntime.CommandRequest) (workruntime.CommandResult, error)
}

// Registrar registers a work. The register use case of package workruntime implements it.
type Registrar interface {
	Execute(ctx context.Context, req workruntime.RegisterWorkRequest) (workruntime.CommandResult, error)
}

// Rebinder moves a work to this computer. The rebind use case of package workruntime implements it.
type Rebinder interface {
	Execute(ctx context.Context, req workruntime.RebindRequest) (workruntime.RebindResult, error)
}

// States reads the current state of one work from the store, and the projection of the work on this computer.
type States interface {
	Load(ctx context.Context, workID string) (work.State, error)
	Projection(ctx context.Context, workID string) (workstate.ProjectionStatus, error)
}

// Catalog lists the ids of the registered works from the store.
type Catalog interface {
	Works(ctx context.Context) ([]string, error)
}

// DutyTimers manages the owner's local one-shot timers through the Work runtime.
type DutyTimers interface {
	Schedule(ctx context.Context, workID string, req workv1.TimerSchedulePayload) (workv1.Timer, error)
	List(ctx context.Context, workID string) ([]workv1.Timer, error)
	Inspect(ctx context.Context, workID, eventID string) (workv1.Timer, error)
	Cancel(ctx context.Context, workID, eventID string) (workv1.Timer, error)
}

// Deps are the use cases and reads the server dispatches to. Each one is required except Rebinder: it is nil when the
// work core has no link to Core (executor none), and the rebind operation is then refused with CodeInvalidRequest.
type Deps struct {
	Transcripts interface {
		FileTranscript(context.Context, string, string, *workv1.FileTranscript) (workv1.FileTranscript, error)
	}
	Commands  Commands
	Registrar Registrar
	Rebinder  Rebinder
	States    States
	Catalog   Catalog
	// Assemblies registers a work from an assembly revision; it is nil without a link to Core (executor none).
	Assemblies AssemblyRegistrar
	// Duty accepts duty events (OpDuty); nil leaves the operation unavailable.
	Duty Duties
	// Timers manages one-shot events for a work's existing duty role; nil leaves the timer operations unavailable.
	Timers DutyTimers
	// AgentPosts handles explicit local agent posting. A nil value leaves it unavailable.
	AgentPosts AgentPosts
	// LocalPlans manages timers scoped to a native participant of a local Work.
	LocalPlans *workruntime.LocalPlans
	// LocalChat owns the autonomous Chat protocol over the installed socket.
	LocalChat *localchat.Service
	// LocalDiscussion owns the independent, private Discussion protocol.
	LocalDiscussion *localdiscussion.Service
	// Workspaces answers the workspace operation; nil leaves it unavailable.
	Workspaces Workspaces
	// FolderSet and FolderShow answer the folder operations (IMPL-067 B5 R3-5b); nil leaves them unavailable.
	FolderSet  FolderSetter
	FolderShow FolderShower
	// Notes holds the reasons the executor gave for the execute requests it holds; nil shows none in the state.
	Notes *workruntime.Notes
	// ParticipantSkills answers the dedicated trusted-host callback for native attempt-bound calls. It is not exposed as
	// a generic owner command.
	ParticipantSkills ParticipantSkills
	// ParticipantTools answers the callback of work_tool, which runs a tool of a role (IMPL-070 B5a, D-129); nil leaves it
	// unavailable.
	ParticipantTools ParticipantTools
	// ParticipantTelegram answers the host callback of the Telegram write gate of an attempt (IMPL-084 phase 3-T4b); nil refuses every write.
	ParticipantTelegram TelegramWrites
	// AssistantActs answers the host callback of one representative action of a local Work (IMPL-083 phase 4 L6); nil refuses it.
	AssistantActs AssistantActs
	// Shells answers the operation that takes the folder of a work for the terminal (D-143); WorkFolders resolves the container id the host
	// names to the work. Either nil leaves the operation unavailable.
	Shells      ShellGate
	WorkFolders WorkFolderIndex
	// Tools answers the terminal command `workcore tools` (OpTools); nil leaves it unavailable.
	Tools ToolAdmin
}

// Server answers protocol requests on one Unix socket for the uid that runs it.
type Server struct {
	listener net.Listener
	deps     Deps
	timeout  time.Duration
	owner    uint32
}

// Listen opens the socket at path for the owner's requests. Its directory must be private, with no
// group or other permission bits. A stale socket file of a process that is gone is removed; a socket
// that still answers is refused with [ErrSocketInUse], and a file that is not a socket is never
// removed. The socket is restricted to 0600. The server refuses to start on a platform without peer
// credentials, and timeout bounds each request.
func Listen(ctx context.Context, path string, deps Deps, timeout time.Duration) (*Server, error) {
	if !peerCredSupported {
		return nil, errPeerUnsupported
	}
	if deps.Commands == nil || deps.Registrar == nil || deps.States == nil || deps.Catalog == nil {
		return nil, errors.New("workapi: every use case of the server is required")
	}
	if timeout <= 0 {
		return nil, errors.New("workapi: the request timeout must be positive")
	}
	if err := checkDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := removeStale(ctx, path); err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on work socket: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("restrict work socket: %w", err)
	}
	return &Server{listener: ln, deps: deps, timeout: timeout, owner: ownUID()}, nil
}

// ownUID returns the uid of this process, the only peer uid the server accepts.
func ownUID() uint32 {
	return uint32(os.Getuid()) //nolint:gosec // G115: a process uid is never negative.
}

// checkDir refuses a socket directory that is not a directory or that other users can reach.
func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("work socket directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return ErrInsecureDir
	}
	return nil
}

// removeStale deletes the socket file of a process that is gone. A live socket is never removed,
// and a path that is not a socket is refused.
func removeStale(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect work socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return ErrNotSocket
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(probeCtx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return ErrSocketInUse
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("probe work socket: %w", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove stale work socket: %w", err)
	}
	return nil
}

// Serve answers requests until ctx ends or Close is called, then waits for the requests in flight.
func (s *Server) Serve(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { _ = s.listener.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept work request: %w", err)
		}
		wg.Go(func() { s.handle(ctx, conn) })
	}
}

// Close stops the listener. The listener removes its socket file, and Serve returns once the
// requests in flight end.
func (s *Server) Close() error {
	return s.listener.Close()
}

// handle answers one connection: it checks the peer, reads one request and writes one answer.
func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(s.timeout)); err != nil {
		return
	}
	if err := checkPeer(s.owner, func() (uint32, error) { return peerUIDOf(conn) }); err != nil {
		writeReply(conn, failed(workv1.CodeUnauthorized, "the caller is not the owner of this work core"))
		return
	}
	body, err := io.ReadAll(io.LimitReader(conn, maxNativeImageRequestBytes+1))
	if err != nil {
		writeReply(conn, failed(workv1.CodeInvalidRequest, "the request could not be read"))
		return
	}
	if len(body) > maxNativeImageRequestBytes || len(body) > MaxRequestBytes && !isNativeImageCompletion(body) {
		writeReply(conn, failed(workv1.CodeRequestTooLarge, "the request is larger than the limit"))
		// The client may still be writing; drain its body so its write completes before the close.
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	timeout := s.timeout
	if isProjectWorkspaceOp(body) {
		timeout = max(timeout, workv1.ProjectWorkspaceTimeout)
	}
	if isToolOp(body) {
		// A tool runs a program: its call may take the time of the run, which the request timeout of the other operations
		// would cut short.
		timeout = max(timeout, workskillv1.MaxToolRequestTimeout)
	}
	if timeout > s.timeout {
		if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
			return
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if raw, ok := s.toolsAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.participantToolAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.workspaceAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.shellAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.folderAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := assistantActAnswer(reqCtx, body, s.deps.AssistantActs); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.participantTelegramAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.participantAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	if raw, ok := s.participantLifecycleAnswer(reqCtx, body); ok {
		_, _ = conn.Write(raw)
		return
	}
	writeReply(conn, s.answer(reqCtx, body))
}

// answer decodes one request strictly and runs it. A request with a field the protocol does not declare, with
// data after its object, or with an id that does not fit workv1.MaxIDBytes is refused with invalid_request before
// any operation runs. A version this server does not speak is refused the same way.
func (s *Server) answer(ctx context.Context, body []byte) workv1.Response {
	var req workv1.Request
	if err := decodeEnvelope(body, &req); err != nil {
		return failed(workv1.CodeInvalidRequest, "the request is not a JSON object of the protocol")
	}
	if checkIDs(req.WorkID, req.ChatID, req.CommandID, req.Actor) != nil {
		return failed(workv1.CodeInvalidRequest, "a field of the request is too long or is not plain text")
	}
	if req.V != workv1.Version {
		return failed(workv1.CodeUnsupportedContract, fmt.Sprintf("this server speaks protocol version %d", workv1.Version))
	}
	if localDiscussionOp(req.Op) {
		return s.localDiscussion(ctx, req)
	}
	if localChatOp(req.Op) {
		return s.localChat(ctx, req)
	}
	if req.ChatID != "" {
		return failed(workv1.CodeInvalidRequest, "chat_id is only accepted by local chat actions")
	}
	switch req.Op {
	case workv1.OpAgentPlan, workv1.OpLocalPlanEvent:
		if s.deps.LocalPlans == nil {
			return failed(workv1.CodeUnknownOp, "local agent plans are unavailable")
		}
		if req.Op == workv1.OpLocalPlanEvent {
			return s.localPlanEvent(ctx, req)
		}
		return s.localPlan(ctx, req)
	case workv1.OpRegisterWork:
		return s.register(ctx, req)
	case workv1.OpAgentPostGrant, workv1.OpAgentPostRevoke, workv1.OpAgentPost, workv1.OpAgentInbox,
		workv1.OpAgentCoordination, workv1.OpAgentAssign, workv1.OpAgentDelegate, workv1.OpAgentCreateLocal, workv1.OpAgentCreateWork, workv1.OpAgentInvite, workv1.OpAgentOwnProfile,
		workv1.OpAgentReady, workv1.OpAgentClaim, workv1.OpAgentSubmit, workv1.OpAgentReview, workv1.OpAgentEnd:
		if s.deps.AgentPosts == nil {
			return failed(workv1.CodeUnknownOp, "local agent posting is unavailable")
		}
		switch req.Op {
		case workv1.OpAgentPostGrant:
			return s.grantAgentPost(ctx, req)
		case workv1.OpAgentPostRevoke:
			return s.revokeAgentPost(ctx, req)
		case workv1.OpAgentInbox:
			return s.agentInbox(ctx, req)
		case workv1.OpAgentCoordination:
			return s.agentCoordination(ctx, req)
		case workv1.OpAgentAssign, workv1.OpAgentDelegate:
			return s.coordinateLocalWork(ctx, req)
		case workv1.OpAgentCreateLocal, workv1.OpAgentCreateWork, workv1.OpAgentInvite:
			return s.createLocalResource(ctx, req)
		case workv1.OpAgentOwnProfile:
			return s.ownLocalAgentProfile(ctx, req)
		case workv1.OpAgentReady:
			return s.localReady(ctx, req)
		case workv1.OpAgentClaim, workv1.OpAgentSubmit, workv1.OpAgentReview, workv1.OpAgentEnd:
			return s.executeLocal(ctx, req)
		default:
			return s.agentPost(ctx, req)
		}
	case workv1.OpLoad:
		return s.load(ctx, req)
	case workv1.OpWorks:
		return s.works(ctx)
	case workv1.OpMessages:
		return s.messages(ctx, req)
	case workv1.OpMessage:
		return s.message(ctx, req)
	case workv1.OpItem:
		return s.item(ctx, req)
	case workv1.OpQuestion:
		return s.question(ctx, req)
	case workv1.OpResult:
		return s.result(ctx, req)
	case workv1.OpHistory:
		return s.history(ctx, req)
	case workv1.OpRebind:
		return s.rebind(ctx, req)
	case OpDuty:
		return s.duty(ctx, req)
	case workv1.OpTimerSchedule:
		return s.scheduleTimer(ctx, req)
	case workv1.OpTimerList:
		return s.listTimers(ctx, req)
	case workv1.OpTimerInspect:
		return s.inspectTimer(ctx, req)
	case workv1.OpTimerCancel:
		return s.cancelTimer(ctx, req)
	case OpPing:
		return s.ping(ctx, req)
	case OpPendingFiles:
		return s.pendingFiles(ctx, req)
	case OpSettleFile:
		return s.settleFile(ctx, req)
	case OpPendingOutFiles:
		return s.pendingOutFiles(ctx, req)
	case OpSettleOutFile:
		return s.settleOutFile(ctx, req)
	case OpFileTranscript:
		return s.fileTranscript(ctx, req)
	case OpKnownFiles:
		return s.knownFiles(ctx, req)
	}
	return s.command(ctx, req)
}

// register runs the register operation. A payload id other than the work_id is refused, and so is an id that does
// not fit the bound of its field.
func (s *Server) register(ctx context.Context, req workv1.Request) workv1.Response {
	var p registerPayload
	if err := decodeStrict(req.Payload, &p); err != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	cfg := p.WorkConfig
	if req.WorkID == "" || (cfg.ID != "" && cfg.ID != req.WorkID) {
		return failed(workv1.CodeInvalidRequest, "work_id must name the work of the payload")
	}
	if err := checkConfig(cfg); err != nil || checkID(p.Assembly) != nil || len(p.Workspace) > workspacePathBound {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	if c := p.LocalCooperatorChange; c != nil {
		if p.PolicyChange != nil || cfg.LocalOnly || cfg.LocalCooperatorID != "" || p.Assembly != "" || p.Workspace != "" || cfg.OwnerID == "" || cfg.ConfigRevision == "" || c.PreviousRevision == "" || c.ParticipantID == "" || checkIDs(c.PreviousRevision, c.ParticipantID) != nil || len(cfg.Participants) != 0 || cfg.RepresentativeID != "" || cfg.Limits != (workv1.Limits{}) {
			return failed(workv1.CodeInvalidRequest, "a local cooperator change names only the owner, the new and previous revisions and the participant")
		}
		res, err := s.deps.Registrar.Execute(ctx, workruntime.RegisterWorkRequest{
			CommandID: req.CommandID, Origin: threadcore.OriginHuman,
			Work:            work.Work{ID: req.WorkID, OwnerID: cfg.OwnerID, ConfigRevision: cfg.ConfigRevision},
			LocalCooperator: &workruntime.LocalCooperatorChange{PreviousRevision: c.PreviousRevision, ParticipantID: c.ParticipantID},
		})
		return commandReply(res, err, commandPayload{})
	}
	if p.PolicyChange != nil {
		if cfg.LocalOnly || cfg.LocalCooperatorID != "" || p.Assembly != "" || p.Workspace != "" || p.OwnerID == "" || p.ConfigRevision == "" || len(p.Participants) != 0 || p.RepresentativeID != "" || p.Limits != (workv1.Limits{}) {
			return failed(workv1.CodeInvalidRequest, "a policy registration names only the owner, new revision and policy change")
		}
		res, err := s.deps.Registrar.Execute(ctx, workruntime.RegisterWorkRequest{CommandID: req.CommandID, Origin: threadcore.OriginHuman, Work: work.Work{ID: req.WorkID, OwnerID: p.OwnerID, ConfigRevision: p.ConfigRevision}, PolicyChange: p.PolicyChange})
		return commandReply(res, err, commandPayload{})
	}
	if (cfg.LocalOnly || cfg.LocalCooperatorID != "") && (p.Assembly != "" || p.Workspace != "") {
		return failed(workv1.CodeInvalidRequest, "a local Work uses its own participant configuration without a Core assembly or policy")
	}
	if p.Assembly != "" {
		return s.registerAssembly(ctx, req, p)
	}
	if p.Workspace != "" {
		return failed(workv1.CodeInvalidRequest, "a work folder is set with an assembly registration only")
	}
	res, err := s.deps.Registrar.Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: req.CommandID,
		Origin:    threadcore.OriginHuman,
		Work:      toWork(cfg, req.WorkID),
	})
	return commandReply(res, err, commandPayload{})
}

// rebind runs the rebind operation: the owner's explicit move of the work named by req.WorkID to this computer. It takes
// no payload, and the command id names the move. A work core with no link to Core refuses it. A refusal of Core keeps
// the refusing code, with a fixed sentence; any other failure of Core is answered by failure.
func (s *Server) rebind(ctx context.Context, req workv1.Request) workv1.Response {
	var none struct{}
	if err := decodeStrict(req.Payload, &none); err != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	if req.WorkID == "" || req.CommandID == "" {
		return failed(workv1.CodeInvalidRequest, "rebind names the work and a command id")
	}
	if s.deps.Rebinder == nil {
		return failed(workv1.CodeInvalidRequest, "rebind needs the link to Core; start the work core with --executor=core")
	}
	res, err := s.deps.Rebinder.Execute(ctx, workruntime.RebindRequest{WorkID: req.WorkID, CommandID: req.CommandID})
	if err != nil {
		if refused, ok := errors.AsType[*workstate.RefusedError](err); ok {
			code := refused.Reason
			if code == "" || checkID(code) != nil {
				code = workv1.CodeInternal
			}
			return workv1.Response{V: workv1.Version, Error: &workv1.Error{Code: code, Message: "Core refused the move of the work to this computer"}}
		}
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	return workv1.Response{V: workv1.Version, Receipt: receiptView(res.Receipt)}
}

// command applies the command named by req.Op with its payload.
func (s *Server) command(ctx context.Context, req workv1.Request) workv1.Response {
	in, p, err := commandInput(req.Op, req.Payload)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	res, err := s.deps.Commands.Execute(ctx, workruntime.CommandRequest{
		WorkID:    req.WorkID,
		CommandID: req.CommandID,
		Actor:     req.Actor,
		Origin:    threadcore.OriginHuman,
		Op:        in,
	})
	return commandReply(res, err, p)
}

// works lists the registered works in the order of the store.
func (s *Server) works(ctx context.Context) workv1.Response {
	ids, err := s.deps.Catalog.Works(ctx)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	return workv1.Response{V: workv1.Version, Works: ids}
}

// ping runs OpPing: a read of the catalog that proves the request handler and the store answer; the ids are not sent.
func (s *Server) ping(ctx context.Context, req workv1.Request) workv1.Response {
	if req.WorkID != "" || req.CommandID != "" || req.Actor != "" || len(req.Payload) != 0 {
		return failed(workv1.CodeInvalidRequest, "ping takes no arguments")
	}
	if _, err := s.deps.Catalog.Works(ctx); err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	return workv1.Response{V: workv1.Version}
}

// workspacePathBound bounds the folder path a register request carries.
const workspacePathBound = 4096

// workspaceAnswer answers the workspace operation, which has its own reply shape, and reports whether the request was
// one. Every other request, also a malformed one, is left to answer, which refuses it as before.
func (s *Server) workspaceAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	var req workv1.Request
	if decodeEnvelope(body, &req) != nil || req.V != workv1.Version || req.Op != workv1.OpWorkspace || checkIDs(req.WorkID, req.CommandID, req.Actor) != nil {
		return nil, false
	}
	return s.workspace(ctx, req), true
}

// writeReply writes the answer and ignores a client that has gone away. An answer above MaxResponseBytes is
// replaced by an internal error, because the client would refuse it. The encoder does not escape '<', '>' and
// '&', which keeps the encoded size of an id within the bound of package workapi.
func writeReply(w io.Writer, resp workv1.Response) {
	_, _ = w.Write(encodeReply(resp))
}

// encodeReply encodes an answer document, or the internal error document when it cannot be encoded or is too large.
func encodeReply(resp any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil || buf.Len() > MaxResponseBytes {
		buf.Reset()
		buf.WriteString(`{"v":1,"error":{"code":"internal","message":"internal error"}}` + "\n")
	}
	return buf.Bytes()
}
