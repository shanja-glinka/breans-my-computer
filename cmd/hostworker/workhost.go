package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/standins"
)

// workSocketName is the file name of the work core socket inside its data directory (config.WorkCoreConfig.SocketPath).
const workSocketName = "workcore.sock"

func nativeWorkImage(runner ports.SessionRunner) func(context.Context, ports.AgentServerSpec, string, string, string) (ports.TurnResult, error) {
	return func(ctx context.Context, spec ports.AgentServerSpec, model, effort, prompt string) (ports.TurnResult, error) {
		launcher, err := codexappserver.NewLauncher(codexappserver.Config{Sessions: runner})
		if err != nil {
			return ports.TurnResult{}, err
		}
		return codexappserver.GenerateImage(ctx, launcher, spec, model, effort, prompt)
	}
}

// workCoreSource asks the local work core, through its socket, which folder belongs to a work (N6).
type workCoreSource struct{ client, projectClient *workapi.Client }

// workParticipantSocket is the host callback of the native participant skills at the work core. The tool client waits for a run of
// a tool (IMPL-070 B5a, D-129), which the client of the other calls does not.
type workParticipantSocket struct {
	client, toolClient *workapi.Client
	projectWorkspace   func() bool
}

var (
	_ ports.WorkRoleToolCaller          = workParticipantSocket{}
	_ hostworker.WorkRoleToolTurnCaller = workParticipantSocket{}
)

// RoleToolCall sends a call of work_tool with the binding of the attempt. A refusal of the work core is a typed answer; only a
// failure of the transport is an error, and then the program may have run.
func (s workParticipantSocket) RoleToolCall(ctx context.Context, binding ports.WorkParticipantBinding, call ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
	return s.RoleToolCallInTurn(ctx, binding, call, "")
}

// RoleToolCallInTurn sends a call of work_tool as RoleToolCall does, with the area of the turn of the calling agent (D-179 item 3).
// The worker gives a non-empty turnDir only to a work core that names workskillv1.FeatureToolTurnDirV1; an empty one leaves the
// field out, so the call is the one an older core reads.
func (s workParticipantSocket) RoleToolCallInTurn(ctx context.Context, binding ports.WorkParticipantBinding, call ports.WorkRoleToolCall, turnDir string) (ports.WorkParticipantResponse, error) {
	out, err := s.toolClient.ParticipantTool(ctx, participantBindingWire(binding), workskillv1.ToolCall{
		Name: call.Name, Arguments: call.Arguments, TurnDir: turnDir, NativeImageStage: call.NativeImageStage, GeneratedImage: call.GeneratedImage,
	})
	if remote, ok := errors.AsType[*workapi.RemoteError](err); ok {
		return ports.WorkParticipantResponse{
			Status: "refused", Effect: "none", Code: remote.Code, Message: remote.Message, Field: "arguments",
			Recovery: []string{"Use this tool's documented schema, or end this turn and report that the tool is unavailable."},
		}, nil
	}
	if err != nil {
		return ports.WorkParticipantResponse{}, err
	}
	var image *ports.WorkParticipantImage
	if out.Image != nil {
		image = &ports.WorkParticipantImage{MIME: out.Image.MIMEType, Data: out.Image.Data}
	}
	return ports.WorkParticipantResponse{
		Status: string(out.Status), Effect: string(out.Effect), Code: out.Code, Message: out.Message, Recovery: out.Recovery, Data: out.Data, Image: image,
		NativeImageGranted: out.NativeImageGranted,
	}, nil
}

var _ ports.WorkParticipantSchemaCaller = workParticipantSocket{}

func (s workParticipantSocket) OpenParticipant(ctx context.Context, binding ports.WorkParticipantBinding, catalogVersion string, skillNames []string) ([]ports.WorkParticipantReceiptNotice, error) {
	opened, err := s.OpenParticipantSchema(ctx, binding, catalogVersion, skillNames)
	return opened.Notices, err
}

// OpenParticipantSchema opens the binding and also returns the action schema the Work core froze the attempt with, so the host offers the actions
// of the journal of decisions to an attempt of the schema coop3 alone (IMPL-071, D-147).
func (s workParticipantSocket) OpenParticipantSchema(ctx context.Context, binding ports.WorkParticipantBinding, catalogVersion string, skillNames []string) (ports.WorkParticipantOpened, error) {
	open := s.client.OpenParticipant
	if s.projectWorkspace != nil && s.projectWorkspace() {
		open = s.client.OpenProjectParticipant
	}
	opened, err := open(ctx, participantBindingWire(binding), catalogVersion, skillNames)
	if err != nil {
		return ports.WorkParticipantOpened{}, err
	}
	notices := make([]ports.WorkParticipantReceiptNotice, len(opened.RecentReceipts))
	for i, receipt := range opened.RecentReceipts {
		notices[i] = ports.WorkParticipantReceiptNotice{
			RequestID: receipt.RequestID, ReceiptID: receipt.ReceiptID, Status: string(receipt.Status), Effect: string(receipt.Effect),
			Code: receipt.Code, Message: receipt.Message, Field: receipt.Field, TargetID: receipt.TargetID, Recovery: slices.Clone(receipt.Recovery),
		}
	}
	return ports.WorkParticipantOpened{
		Notices: notices, SchemaKind: opened.SchemaKind, RoleImageOutput: opened.RoleImageOutput, ProjectWorkspace: opened.ProjectWorkspace,
		Lead: opened.Lead, Engineer: opened.Engineer, Trial: opened.Trial,
	}, nil
}

func (s workParticipantSocket) ParticipantCall(ctx context.Context, binding ports.WorkParticipantBinding, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	wireCall := workskillv1.Call{RequestID: call.RequestID, Operation: call.Operation, Args: call.Args}
	out, err := s.client.ParticipantCall(ctx, participantBindingWire(binding), wireCall)
	if refusal, known := participantRemoteRefusal(call, err); known {
		return refusal, nil
	}
	return ports.WorkParticipantResponse{
		RequestID: out.RequestID, ReceiptID: out.ReceiptID, Status: string(out.Status), Effect: string(out.Effect),
		Code: out.Code, Message: out.Message, Field: out.Field, TargetID: out.TargetID, Recovery: out.Recovery, Data: out.Data,
	}, err
}

func participantRemoteRefusal(call ports.WorkParticipantCall, err error) (ports.WorkParticipantResponse, bool) {
	remote, ok := errors.AsType[*workapi.RemoteError](err)
	if !ok {
		return ports.WorkParticipantResponse{}, false
	}
	response := ports.WorkParticipantResponse{RequestID: call.RequestID, Status: "refused", Effect: "none", Code: remote.Code, Message: remote.Message, Field: "arguments"}
	switch remote.Code {
	case workv1.CodeFingerprintMismatch:
		response.Code, response.Field = "request_id_conflict", "request_id"
		response.Recovery = []string{"Use work_receipt with the original_request_id to inspect the original request; use a new request_id for corrected arguments."}
	case workv1.CodeUnknownWork:
		response.Field = "work_binding"
		response.Recovery = []string{"End this turn and report that its host-bound Work is unavailable; do not select another Work id."}
	case workv1.CodeInvalidRequest, workv1.CodeRequestTooLarge, workv1.CodeUnknownOp:
		response.Recovery = []string{"Use this tool's documented schema and bounds, then use a new request_id for the corrected call."}
	case workv1.CodeUnauthorized, workv1.CodeUnsupportedContract:
		response.Field = "work_binding"
		response.Recovery = []string{"End this turn and report the host-bound participant capability refusal; do not retry with another identity."}
	default:
		return ports.WorkParticipantResponse{}, false
	}
	return response, true
}

func (s workParticipantSocket) CloseParticipant(ctx context.Context, binding ports.WorkParticipantBinding) error {
	return s.client.CloseParticipant(ctx, participantBindingWire(binding))
}

func (s workParticipantSocket) CloseParticipantUnstarted(ctx context.Context, binding ports.WorkParticipantBinding) error {
	return s.client.CloseParticipantUnstarted(ctx, participantBindingWire(binding))
}

func participantBindingWire(binding ports.WorkParticipantBinding) workskillv1.Binding {
	ref := workskillv1.AttemptRef{WorkID: binding.Ref.WorkID, ExecutionRequestID: binding.Ref.ExecutionRequestID}
	return workskillv1.Binding{Ref: ref, HostAttemptID: binding.HostAttemptID, HostFence: binding.HostFence, HostGeneration: binding.HostGeneration}
}

var _ ports.WorkTelegramCaller = workParticipantSocket{}

// TelegramAuthorize asks the work core for the grant of one Telegram write of the bound attempt. A refusal of the work core is a
// [*ports.TelegramWriteRefused]; a failure of the transport, or a work core that does not know the operation, is a plain error, and then
// nothing is sent.
func (s workParticipantSocket) TelegramAuthorize(ctx context.Context, binding ports.WorkParticipantBinding, call ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	grant, err := s.client.TelegramAuthorize(ctx, participantBindingWire(binding), workapi.TelegramAuthorizeRequest{
		Tool: call.Tool, ActionKey: call.ActionKey, Peer: call.Peer, Summary: call.Summary,
	})
	if err != nil {
		return ports.TelegramWriteGrant{}, telegramSocketError(err)
	}
	return ports.TelegramWriteGrant{GrantID: grant.GrantID, RandomID: grant.RandomID, Signer: grant.Signer}, nil
}

// TelegramReport gives the work core the receipt of a granted write.
func (s workParticipantSocket) TelegramReport(ctx context.Context, binding ports.WorkParticipantBinding, grant ports.TelegramWriteGrant, receipt ports.TelegramWriteReceipt) error {
	return telegramSocketError(s.client.TelegramReport(ctx, participantBindingWire(binding), workapi.TelegramReportRequest{
		GrantID: grant.GrantID, Status: string(receipt.Status), MessageIDs: receipt.MessageIDs, Peer: receipt.Peer, Code: receipt.Code,
	}))
}

// telegramSocketError turns the typed refusal of the work core into the refusal of the port and leaves every other error as it is.
func telegramSocketError(err error) error {
	if refusal, ok := errors.AsType[*workapi.TelegramRefusal](err); ok {
		return &ports.TelegramWriteRefused{Code: refusal.Code, Message: refusal.Message}
	}
	return err
}

// newWorkTelegramCaller returns the link of the host to the Telegram write gate of the work core in workCoreDir, or nil without a work core.
func newWorkTelegramCaller(workCoreDir string) ports.WorkTelegramCaller {
	if workCoreDir == "" {
		return nil
	}
	return workParticipantSocket{client: workapi.NewClient(filepath.Join(workCoreDir, workSocketName), 5*time.Second)}
}

func newWorkParticipantCaller(workCoreDir string, projectWorkspace func() bool) ports.WorkParticipantCaller {
	if workCoreDir == "" {
		return nil
	}
	path := filepath.Join(workCoreDir, workSocketName)
	return workParticipantSocket{client: workapi.NewClient(path, 5*time.Second), toolClient: workapi.NewClient(path, workskillv1.MaxToolRequestTimeout), projectWorkspace: projectWorkspace}
}

// Reserve implements [hostworker.ShellGate] over the socket of the work core.
func (s workCoreSource) Reserve(ctx context.Context, containerID, id, session, tmux string) (hostworker.ShellGrant, error) {
	a, err := s.client.ShellGate(ctx, workapi.ShellRequest{Action: workapi.ShellActionReserve, ContainerID: containerID, ID: id, Session: session, Tmux: tmux})
	return hostworker.ShellGrant{Granted: a.Granted, Reason: a.Reason, Generation: a.Generation, State: a.State}, err
}

// Settle implements [hostworker.ShellGate].
func (s workCoreSource) Settle(ctx context.Context, containerID, id, outcome string) (string, error) {
	a, err := s.client.ShellGate(ctx, workapi.ShellRequest{Action: workapi.ShellActionSettle, ContainerID: containerID, ID: id, Outcome: outcome})
	return a.State, err
}

// State implements [hostworker.ShellGate].
func (s workCoreSource) State(ctx context.Context, containerID, id string) (string, error) {
	a, err := s.client.ShellGate(ctx, workapi.ShellRequest{Action: workapi.ShellActionState, ContainerID: containerID, ID: id})
	return a.State, err
}

// Report implements [hostworker.ShellGate].
func (s workCoreSource) Report(ctx context.Context, containerID string, names []string) error {
	_, err := s.client.ShellGate(ctx, workapi.ShellRequest{Action: workapi.ShellActionReport, ContainerID: containerID, Names: names})
	return err
}

func (s workCoreSource) Workspace(ctx context.Context, containerID string) (hostworker.WorkspaceRef, error) {
	answer, err := s.client.Workspace(ctx, containerID)
	if err != nil {
		return hostworker.WorkspaceRef{}, err
	}
	return hostworker.WorkspaceRef{RealPath: answer.RealPath, Mode: answer.Mode, Generation: answer.Generation, Unprepared: answer.Unprepared}, nil
}

// ProjectWorkspace resolves the already-open host attempt on the private Work core socket.
func (s workCoreSource) ProjectWorkspace(ctx context.Context, containerID string, binding ports.WorkParticipantBinding, mode string) (hostworker.WorkspaceRef, error) {
	answer, err := s.projectClient.ProjectWorkspace(ctx, containerID, participantBindingWire(binding), mode)
	if err != nil {
		return hostworker.WorkspaceRef{}, err
	}
	return hostworker.WorkspaceRef{RealPath: answer.RealPath, Mode: answer.Mode, Generation: answer.Generation, Unprepared: answer.Unprepared}, nil
}

// newWorkHost builds the Work folder and MCP support of a personal computer (IMPL-067 B4 items 10 to 15), a personal fake host
// included: its fake CLI runs a Work turn without touching any folder (smoke 3), so a dev stand can run a work on it. Any other
// host gets none: it announces no workspace capability and refuses a Work grant. A definition file or a directory that cannot be used is logged and
// leaves the feature out, never half on.
func newWorkHost(cfg config.HostWorkerConfig, state, workCoreDir string, logger *slog.Logger) *hostworker.WorkHost {
	if cfg.PersonalKeyRoot == "" {
		return nil
	}
	settings, err := config.LoadWorkHost()
	if err != nil {
		logger.Warn("work folders are off", slog.Any("error", err))
		return nil
	}
	return newWorkHostFrom(settings, state, workCoreDir, programHome(), logger)
}

// programHome returns the real home directory of the installed program this worker runs from ($BREANS_HOME: bin/,
// current, versions/, computer/, state/), found from the real path of the worker's own executable, or "" when the worker
// does not run from a version directory. No work folder may equal, contain or lie in it (IMPL-067 B5c, Sol r2 Assignment): a turn
// that could write there could replace the programs, the work core among them, between their check and their start.
func programHome() string {
	l, err := resolveLayout("")
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(l.Home); err == nil {
		return resolved
	}
	return l.Home
}

// newWorkHostFrom is [newWorkHost] with the environment settings already read; program is the home directory of the
// installed program ("" for a worker that does not run from one).
func newWorkHostFrom(settings config.WorkHostConfig, state, workCoreDir, program string, logger *slog.Logger) *hostworker.WorkHost {
	home := settings.Home
	probeRoot := filepath.Join(state, "work-probe")
	if err := os.MkdirAll(probeRoot, 0o700); err != nil {
		logger.Warn("work folders are off: no probe directory", slog.Any("error", err))
		return nil
	}
	codexHome, claudeDir := orDefault(settings.CodexHome, filepath.Join(home, ".codex")), orDefault(settings.ClaudeConfigDir, filepath.Join(home, ".claude"))
	deny := []string{
		workCoreDir, codexHome, claudeDir, filepath.Join(home, ".claude.json"), filepath.Join(home, ".ssh"), filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".aws"), filepath.Join(home, ".config"), filepath.Join(home, "Library", "Keychains"),
	}
	forbidden := []string{workCoreDir, state, codexHome, claudeDir}
	if program != "" {
		forbidden = append(forbidden, program)
	}
	// The Telegram session and its media live under HOST_STATE_ROOT (telegramclient: <state>/telegram), not under the program home.
	deny = append(deny, filepath.Join(state, "telegram"))
	host := &hostworker.WorkHost{
		Rules:     hostworker.FolderRules{Home: home, Forbidden: forbidden, UID: os.Getuid()},
		ReadRoots: toolchainRoots(),
		DenyPaths: deny,
		ProbeRoot: probeRoot,
	}
	if workCoreDir != "" {
		path := filepath.Join(workCoreDir, workSocketName)
		host.Source = workCoreSource{client: workapi.NewClient(path, 5*time.Second), projectClient: workapi.NewClient(path, workv1.ProjectWorkspaceTimeout+5*time.Second)}
	}
	servers, err := hostworker.LoadWorkMCP(filepath.Join(state, "work-mcp.json"), config.LookupMCPSecret)
	if err != nil {
		logger.Warn("work MCP definitions are off", slog.Any("error", err))
	} else if len(servers) > 0 {
		host.MCP, host.ListTools = servers, hostworker.ListWorkMCPTools
	}
	return host
}

// sandboxStandIns watches a work folder where the sandboxes lay stand-ins into it; those of macOS lay none.
func sandboxStandIns(goos string) func(folder string) hostworker.StandIns {
	if goos != "linux" {
		return nil
	}
	return func(folder string) hostworker.StandIns { return standins.Look(folder) }
}

// toolchainRoots are the directories of developer tools the sandboxed tools of a Work turn may read besides the system minimum.
func toolchainRoots() []string {
	node, _ := exec.LookPath("node")
	home, _ := os.UserHomeDir()
	return toolchainRootsFor(runtime.GOOS, node, home)
}

// toolchainRootsFor adds only the active Node version when it is installed below the owner's standard NVM versions directory.
// The profile reads that version directory and adds its bin directory to PATH; it never opens the owner's whole home or NVM tree.
func toolchainRootsFor(goos, node, home string) []string {
	var roots []string
	switch goos {
	case "darwin":
		roots = []string{"/opt/homebrew", "/usr/local", "/Library/Developer/CommandLineTools"}
	default:
		roots = []string{"/usr/local"}
	}
	if goos == "darwin" || goos == "linux" {
		if root := nvmNodeToolchainRoot(node, home); root != "" {
			roots = append([]string{root}, roots...)
		}
	}
	return roots
}

// nvmNodeToolchainRoot returns the one installed NVM version that owns nodePath, or empty unless it is a regular executable at
// ~/.nvm/versions/node/v<major>.<minor>.<patch>/bin/node. Every path is resolved first so a link outside that tree is refused.
func nvmNodeToolchainRoot(nodePath, home string) string {
	if !filepath.IsAbs(nodePath) || !filepath.IsAbs(home) {
		return ""
	}
	canonicalHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return ""
	}
	versionsRoot := filepath.Join(canonicalHome, ".nvm", "versions", "node")
	canonicalVersionsRoot, err := filepath.EvalSymlinks(versionsRoot)
	if err != nil || canonicalVersionsRoot != versionsRoot {
		return ""
	}
	canonicalNode, err := filepath.EvalSymlinks(nodePath)
	if err != nil {
		return ""
	}
	relative, err := filepath.Rel(versionsRoot, canonicalNode)
	if err != nil {
		return ""
	}
	parts := strings.Split(relative, string(filepath.Separator))
	if len(parts) != 3 || !validNVMNodeVersion(parts[0]) || parts[1] != "bin" || parts[2] != "node" {
		return ""
	}
	root := filepath.Join(versionsRoot, parts[0])
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil || canonicalRoot != root {
		return ""
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return ""
	}
	nodeInfo, err := os.Stat(canonicalNode)
	if err != nil || !nodeInfo.Mode().IsRegular() || nodeInfo.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return root
}

// validNVMNodeVersion recognizes the directory spelling of a stable semantic version managed by NVM.
func validNVMNodeVersion(version string) bool {
	if !strings.HasPrefix(version, "v") {
		return false
	}
	parts := strings.Split(version[1:], ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// orDefault returns value, or the fallback when it is empty.
func orDefault(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
