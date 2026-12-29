package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/filechange"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/folderwritedialog"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

var (
	_ hostworker.VariableRoleRunner              = personalRoleRunner{}
	_ ports.PersonalRoleCommandRunner            = personalRoleRunner{}
	_ ports.PersonalRoleImageOutputCommandRunner = personalRoleRunner{}
	_ ports.PersonalRoleToolPolicy               = personalRoleRunner{}
	_ ports.PersonalRoleCallJournal              = personalRoleRunner{}
	_ ports.PersonalRoleToolFingerprinter        = personalRoleRunner{}
	_ hostworker.ScopedRoleRunner                = personalRoleRunner{}
	_ hostworker.SkillRoleRunner                 = personalRoleRunner{}
)

type personalRoleRunner struct {
	assistant *hostworker.AssistantLoops
	policy    *worksqlite.PersonalRolePolicy
	journal   *hostjournal.Journal
}

func (personalRoleRunner) RunPersonalRole(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	if tool.ImageOutputVersion != 0 {
		return (personalRoleRunner{}).RunPersonalRoleImage(ctx, dir, tool, values)
	}
	run, err := (roletoolrun.Executor{}).RunPersonalRole(ctx, dir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Output: run.Output, ExitCode: run.ExitCode, Truncated: run.Truncated, TimedOut: run.TimedOut,
		StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
	}, nil
}

func (personalRoleRunner) RunPersonalRoleImage(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	run, err := (roletoolrun.Executor{}).RunPersonalRoleImage(ctx, dir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Code: run.Code, Message: run.Message, Output: run.Output, ExitCode: run.ExitCode,
		Truncated: run.Truncated, TimedOut: run.TimedOut, StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
		ImageMIMEType: run.ImageMIMEType, ImageData: run.ImageData,
	}, nil
}

func (personalRoleRunner) PersonalRoleToolFingerprint(tool orchv1.PersonalRoleTool) (string, error) {
	return roletoolrun.PersonalRoleFingerprint(tool)
}

func (r personalRoleRunner) ToolDecision(ctx context.Context, ownerID, fingerprint string) (string, error) {
	if r.policy == nil {
		return "", errors.New("personal role policy is unavailable")
	}
	return r.policy.ToolDecision(ctx, ownerID, fingerprint)
}

func (r personalRoleRunner) PersonalRoleToolAllowed(ctx context.Context, ownerID, fingerprint string) (bool, error) {
	if r.policy == nil {
		return false, errors.New("personal role policy is unavailable")
	}
	return r.policy.PersonalRoleToolAllowed(ctx, ownerID, fingerprint)
}

func (r personalRoleRunner) BeginPersonalRoleTool(ctx context.Context, attemptID string, fence int64, ownerID, roleRevisionID, toolName, fingerprint string) (ports.PersonalRoleCallAudit, error) {
	if r.journal == nil {
		return ports.PersonalRoleCallAudit{}, errors.New("personal role audit journal is unavailable")
	}
	return r.journal.BeginPersonalRoleTool(ctx, attemptID, fence, ownerID, roleRevisionID, toolName, fingerprint)
}

func (r personalRoleRunner) FinishPersonalRoleTool(ctx context.Context, attemptID string, fence int64, auditID, outcome string) error {
	if r.journal == nil {
		return errors.New("personal role audit journal is unavailable")
	}
	return r.journal.FinishPersonalRoleTool(ctx, attemptID, fence, auditID, outcome)
}

// RunScopedPersonalRole runs a role call of a protected Chat or helper turn: observation only, or the navigation the owner allowed.
func (r personalRoleRunner) RunScopedPersonalRole(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string, run hostworker.ScopedRoleRun) (ports.PersonalRoleToolResult, error) {
	if run.ObserveOnly && !hostworker.ObservationalPersonalRoleTool(tool) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "Only observation is allowed for this task."}, nil
	}
	scope := personalupdate.DesktopRoleScope{OuterActionKey: run.ActionKey, ObserveOnly: run.ObserveOnly}
	return r.RunPersonalRole(personalupdate.WithDesktopRoleScope(ctx, scope), dir, tool, values)
}

// BindSkillCall gives a command of a skill what the server froze for its helper: the basis of a meeting command (IMPL-117) or the mark
// of an action of the personal assistant (D-223).
func (personalRoleRunner) BindSkillCall(ctx context.Context, command string, parent *orchv1.LoopParent) (bound context.Context, refusal string) {
	return roletoolrun.BindSkillCall(ctx, command, parent)
}

// WithFileChange passes the run and the current permission's words to the file-change command.
func (personalRoleRunner) WithFileChange(ctx context.Context, run, words string) context.Context {
	return roletoolrun.WithFileChange(ctx, run, words)
}

// RunSkillPersonalRole runs a command a skill gives a computer task's helper as Work runs a role command (IMPL-085, D-195 item 12): the
// same executor in the helper's folder, which "workcore doc" is told it may write, without the desktop scope of a protected turn.
func (personalRoleRunner) RunSkillPersonalRole(ctx context.Context, folder, turnDir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	if tool.ImageOutputVersion != 0 {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "A command of a skill that returns an image does not run in a helper's folder."}, nil
	}
	run, err := (roletoolrun.Executor{}).RunSkillPersonalRole(ctx, folder, turnDir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Output: run.Output, ExitCode: run.ExitCode, Truncated: run.Truncated, TimedOut: run.TimedOut,
		StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
	}, nil
}

type fileChangeJournal struct{ *filechange.Store }

func newHostFileChanges(dataDir, keyRoot, state string, sink hostworker.FileChangeSink, log *slog.Logger) (*hostworker.FileChanges, error) {
	if dataDir == "" || sink == nil {
		return nil, nil
	}
	account, err := user.Current()
	if err != nil || !filepath.IsAbs(account.HomeDir) {
		return nil, errors.New("file changes need the owner's home directory")
	}
	pol := workruntime.OwnerFolderPolicy(filepath.Clean(account.HomeDir), os.Getuid(), orch.SystemDirectories(), dataDir, keyRoot, programHome(), state)
	desk, err := ownerdesk.Open(dataDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Dir(desk.ChangesDir()))
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("file changes need a private desk directory")
	}
	checkFolder := func(name string) (ownerdesk.Folder, error) {
		folder, err := desk.ChangeFolder(name, func(path string) (string, error) { return workruntime.CheckDeskFolder(path, pol) })
		if err != nil {
			return ownerdesk.Folder{}, &filechange.Fault{Problem: filechange.FolderMoved}
		}
		return folder, nil
	}
	var syncer *hostworker.FileChanges
	opt := filechange.Options{
		Folder: func(name string) (filechange.Folder, error) {
			f, err := checkFolder(name)
			return filechange.Folder{Name: f.Name, Path: f.Path, Writable: f.WritableAt != nil, Holds: f.Holds}, err
		},
		CheckName: ownerdesk.CheckDeskFileName,
	}
	if runtime.GOOS == "darwin" {
		dialog := folderwritedialog.New()
		// The journal calls both hooks in order under its shared lock. Take the window slot before publishing the prompt.
		var working filechange.Result
		opt.OnWorking = func(_ context.Context, result filechange.Result) { working = result }
		opt.AskWrite = func(ctx context.Context, folder filechange.Folder) error {
			result := working
			working = filechange.Result{}
			chosen, err := checkFolder(folder.Name)
			if err != nil {
				return err
			}
			current, err := os.Lstat(chosen.Path)
			if err != nil || !current.IsDir() || chosen.Path != folder.Path || folder.Holds == nil || !folder.Holds(current) || !chosen.Holds(current) {
				return &filechange.Fault{Problem: filechange.FolderMoved}
			}
			if err := desk.TakeWriteWindow(ctx, time.Now()); err != nil {
				return &filechange.Fault{Problem: filechange.NoWindow}
			}
			if result.OrderID != "" {
				syncer.ReportWorking(ctx, fileChangeResult(result))
			}
			allow, err := dialog.Ask(ctx, chosen.Name)
			if err != nil {
				return &filechange.Fault{Problem: filechange.NoWindow}
			}
			if !allow {
				return &filechange.Fault{Problem: filechange.FolderRefused}
			}
			if err := desk.AllowWrite(ctx, chosen, time.Now()); err != nil {
				return &filechange.Fault{Problem: filechange.FolderMoved}
			}
			return nil
		}
	}
	store, err := filechange.Open(desk.ChangesDir(), opt)
	if err != nil {
		return nil, err
	}
	syncer = hostworker.NewFileChanges(fileChangeJournal{store}, sink, log)
	return syncer, nil
}

func (j fileChangeJournal) Pending(ctx context.Context) ([]orchv1.FileChange, []string, []orchv1.FileChangeResult, error) {
	pending, err := j.Store.Pending(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	shown := make([]orchv1.FileChange, 0, len(pending.Shown))
	for _, c := range pending.Shown {
		items := make([]orchv1.FileChangeItem, len(c.Items))
		for i, item := range c.Items {
			items[i] = orchv1.FileChangeItem(item)
		}
		shown = append(shown, orchv1.FileChange{
			ID: c.ID, RequestID: c.RequestID, At: c.At, State: orchv1.FileChangeState(c.State),
			Why: orchv1.FileChangeWhy(c.Why), Files: fileChangeFiles(c.Files), Items: items, UndoUntil: c.UndoUntil,
		})
	}
	results := make([]orchv1.FileChangeResult, 0, len(pending.Results))
	for _, r := range pending.Results {
		results = append(results, fileChangeResult(r))
	}
	return shown, pending.Held, results, nil
}

func (j fileChangeJournal) MarkResults(ctx context.Context, delivered ...orchv1.FileChangeResult) error {
	results := make([]filechange.Result, 0, len(delivered))
	for _, r := range delivered {
		results = append(results, filechange.Result{ID: r.ID, OrderID: r.OrderID})
	}
	return j.Store.MarkResults(ctx, results...)
}

func (j fileChangeJournal) Execute(ctx context.Context, order orchv1.FileChangeOrder) (orchv1.FileChangeResult, error) {
	if order.Do == orchv1.FileChangeApply && len(order.Items) == 0 {
		result, err := j.Apply(ctx, order.ID, order.OrderID)
		return fileChangeResult(result), err
	}
	result, err := j.Undo(ctx, order.ID, order.OrderID, order.Items, filechange.Mode(order.Do))
	return fileChangeResult(result), err
}

func fileChangeResult(r filechange.Result) orchv1.FileChangeResult {
	return orchv1.FileChangeResult{
		ID: r.ID, OrderID: r.OrderID, State: orchv1.FileChangeState(r.State),
		Problem: orchv1.FileChangeProblem(r.Problem), Files: fileChangeFiles(r.Files), Returned: r.Returned, NewFile: r.NewFile, Beside: r.Beside,
	}
}

func fileChangeFiles(files []filechange.File) []orchv1.FileChangeFile {
	var out []orchv1.FileChangeFile
	for _, f := range files {
		out = append(out, orchv1.FileChangeFile{
			N: f.N, Folder: f.Folder, Path: f.Path, Kind: f.Kind,
			Created: f.Created, Recalculates: f.Recalculates, Applied: f.Applied, Problem: orchv1.FileChangeProblem(f.Problem),
		})
	}
	return out
}

// VariablesReady reports whether the owner connected the local registry.
func (r personalRoleRunner) VariablesReady() bool { return r.assistant.VariablesReady() }

// VariableRoleAccess checks the original conversation and its signed access.
func (r personalRoleRunner) VariableRoleAccess(parent *orchv1.LoopParent) (eligible, press bool) {
	return r.assistant.VariableRoleAccess(parent)
}

// RunVariableRole expands the frozen template as usual, then calls the isolated executor.
func (r personalRoleRunner) RunVariableRole(ctx context.Context, parent *orchv1.LoopParent, folder string, tool orchv1.PersonalRoleTool, values map[string]string) ports.PersonalRoleToolResult {
	invalid := ports.PersonalRoleToolResult{Code: "invalid_arguments", Message: "The command does not match the authorized template."}
	template, fault := clisupport.CommandArgv(tool.Command)
	if fault != "" || tool.ImageOutputVersion != 0 || tool.ChecksResult || tool.ChecksBatch ||
		(len(template) > 0 && template[0] == "workcore" && (tool.ChangesState || !clisupport.DemandTemplate(template, tool.Variables))) {
		return invalid
	}
	declared := make([]roletoolexec.Argument, 0, len(tool.Arguments))
	for _, a := range tool.Arguments {
		declared = append(declared, roletoolexec.Argument{Name: a.Name, Required: a.Required})
	}
	argv, err := roletoolexec.Argv(template, declared, values)
	if err != nil {
		return invalid
	}
	return r.assistant.RunVariableRole(ctx, parent, folder, argv, tool.Variables)
}
