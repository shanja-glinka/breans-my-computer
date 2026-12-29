// Package roletoolrun joins the tool of a role of the domain to the executor of programs: it reads the command of the tool as the
// words of one program call and hands them, with the values of the arguments, to roletoolexec, which runs them without a shell
// (IMPL-070 B5a, D-129). It decides nothing about who may run a tool: the work core runs only a tool the owner allowed.
package roletoolrun

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// Executor runs tools of roles on this computer.
type Executor struct{}

// WriteDesktopSelection stages the selected PNG in the private turn directory.
func (Executor) WriteDesktopSelection(ctx context.Context, turnDir, name string, data []byte) error {
	destination, err := safefile.Open(ctx, turnDir)
	if err != nil {
		return err
	}
	defer func() { _ = destination.Close() }()
	return destination.Replace(ctx, name, data, 0o600)
}

var (
	_ workruntime.ToolExecutor = Executor{}
	_ workruntime.GroupProver  = Executor{}

	_ workruntime.ProjectToolExecutor = Executor{}
)

const personalRoleImagePixelsMax int64 = 16 << 20

// PersonalRoleImageRun is one personal role command result with a validated PNG kept out of the legacy text output.
type PersonalRoleImageRun struct {
	ExitCode      int
	Output        string
	Truncated     bool
	TimedOut      bool
	StopFailed    bool
	StopUnproven  bool
	Code          string
	Message       string
	ImageMIMEType string
	ImageData     []byte
}

// toolEnv is the environment of a run that tells the program where it may read and write (D-179 item 3): the place ctx
// carries, or no work folder and no turn area when it carries none (a tool of a personal role, a check), so a program of the
// computer that obeys it reads and writes nothing. The executor gives it only to "workcore doc"; any other program of a role gets
// none of it (roletoolexec.RunWithEnv). A run of a meeting command also carries its confirmed scope and the owner's links
// (IMPL-117); without them that command refuses. Only a file-change command gets the owner's words.
func toolEnv(ctx context.Context, argv ...string) []string {
	place, ok := workruntime.ToolPlaceFrom(ctx)
	if !ok || (place.Mode != workbridgev1.WorkspaceRead && place.Mode != workbridgev1.WorkspaceWrite) {
		place.Folder, place.Mode = "", workbridgev1.WorkspaceNone
	}
	env := []string{
		roletoolexec.EnvWorkFolder + "=" + place.Folder,
		roletoolexec.EnvFolderMode + "=" + place.Mode,
		roletoolexec.EnvTurnDir + "=" + place.TurnDir,
	}
	if place.Own {
		env = append(env, roletoolexec.EnvFolderOwn+"=1")
	}
	if at := place.Attempt; at.ExecutionID != "" {
		env = append(env, roletoolexec.EnvExecution+"="+at.ExecutionID, roletoolexec.EnvItem+"="+at.ItemID, roletoolexec.EnvParticipant+"="+at.ParticipantID)
	}
	if basis, ok := workruntime.MeetingBasisFrom(ctx); ok && basis.Scope != "" {
		env = append(env,
			roletoolexec.EnvScope+"="+basis.Scope,
			roletoolexec.EnvOwnerLinks+"="+meetingv1.EncodeLinks(basis.OwnerLinks))
	}
	if request := personalAction(ctx); request != "" {
		env = append(env, roletoolexec.EnvPersonal+"="+request)
		if len(argv) >= 3 && argv[0] == roletoolexec.SelfProgram && argv[1] == "file" && argv[2] == "change" {
			call, _ := ctx.Value(fileChangeKey{}).(fileChangeCall)
			if call.run != "" {
				env = append(env, roletoolexec.EnvRun+"="+call.run)
			}
			if call.words != "" {
				env = append(env, roletoolexec.EnvOwnerWords+"="+call.words)
			}
		}
	}
	return env
}

// RunsProject reports a tool of a role of Breans whose older command runs as "workcore project" in a Work.
func (Executor) RunsProject(tool workrole.Tool) bool {
	template, err := tool.Argv()
	if err != nil {
		return false
	}
	_, ok := roletoolexec.ProjectCommand(tool.Name, template)
	return ok
}

// GroupAbsent reports that the process group pgid of an earlier run has no process (kill(-pgid, 0) answers ESRCH).
func (Executor) GroupAbsent(pgid int) bool { return roletoolexec.GroupAbsent(pgid) }

// Run builds the words of the command of the tool with the values and runs them in dir within timeout. A value the command cannot
// take is an error that wraps [workruntime.ErrToolArguments]; a command that cannot run, or a program that cannot be started, is
// any other error.
func (Executor) Run(ctx context.Context, dir string, tool workrole.Tool, values map[string]string, timeout time.Duration) (workruntime.ToolRun, error) {
	if len(tool.Variables) > 0 {
		return workruntime.ToolRun{}, workruntime.ErrToolCommand
	}
	if tool.ImageOutputVersion != 0 {
		return workruntime.ToolRun{}, errors.New("typed image output is available only through personal-role execution")
	}
	template, err := tool.Argv()
	if err != nil {
		return workruntime.ToolRun{}, fmt.Errorf("the command of tool %q is not valid: %w", tool.Name, err)
	}
	// Only a Work has a project; a helper of the owner runs the same words with the hands of the owner.
	if basis, ok := workruntime.MeetingBasisFrom(ctx); ok {
		if _, isWork := meetingv1.WorkOf(basis.Scope); isWork {
			if argv, ok := roletoolexec.ProjectCommand(tool.Name, template); ok {
				template = argv
			}
		}
	}
	declared := make([]roletoolexec.Argument, 0, len(tool.Arguments))
	for _, a := range tool.Arguments {
		declared = append(declared, roletoolexec.Argument{Name: a.Name, Required: a.Required})
	}
	argv, err := roletoolexec.Argv(template, declared, values)
	if errors.Is(err, roletoolexec.ErrArgument) {
		return workruntime.ToolRun{}, fmt.Errorf("%w: %s", workruntime.ErrToolArguments, err.Error())
	}
	if err != nil {
		return workruntime.ToolRun{}, err
	}
	res, err := roletoolexec.RunWithEnv(ctx, dir, argv, toolEnv(ctx, argv...), timeout)
	if errors.Is(err, personalupdate.ErrDesktopBusy) {
		return workruntime.ToolRun{}, workruntime.ErrDesktopBusy
	}
	if errors.Is(err, roletoolexec.ErrSelfCommand) {
		return workruntime.ToolRun{}, fmt.Errorf("%w: %w", workruntime.ErrToolCommand, err)
	}
	if err != nil {
		return workruntime.ToolRun{}, err
	}
	return workruntime.ToolRun{
		ExitCode: res.ExitCode, Output: res.Output, Truncated: res.Truncated, TimedOut: res.TimedOut,
		Leftover: res.Leftover, StopFailed: res.StopFailed, StopUnproven: res.StopUnproven,
	}, nil
}

// RunPersonalRole validates and executes one task-frozen Messenger role tool through the same no-shell runner used by Work roles.
func (e Executor) RunPersonalRole(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (workruntime.ToolRun, error) {
	if tool.ImageOutputVersion != 0 {
		return workruntime.ToolRun{}, errors.New("typed image output requires the personal-role image runner")
	}
	validated, err := personalRoleWorkTool(tool)
	if err != nil {
		return workruntime.ToolRun{}, err
	}
	argv, err := validated.Argv()
	if err != nil {
		return workruntime.ToolRun{}, err
	}
	scope, protected := personalupdate.DesktopRoleScopeFrom(ctx)
	if protected && !protectedRoleCommand(argv, scope.ObserveOnly) {
		return workruntime.ToolRun{}, workruntime.ErrToolCommand
	}
	result, err := e.Run(ctx, dir, validated, values, workruntime.ToolRunTimeout)
	if protected && clisupport.IsDesktopObservationCommand(argv) {
		switch {
		case errors.Is(err, roletoolexec.ErrTemplate), errors.Is(err, personalupdate.ErrDesktopLease):
			return workruntime.ToolRun{ExitCode: 1, Output: `{"ok":false,"error":"desktop_unavailable_or_unverified"}`}, nil
		case errors.Is(err, workruntime.ErrDesktopBusy):
			return workruntime.ToolRun{ExitCode: 1, Output: `{"ok":false,"error":"desktop_busy"}`}, nil
		}
	}
	if err != nil {
		return workruntime.ToolRun{}, err
	}
	return result, nil
}

// RunSkillPersonalRole runs a command a skill gives a computer task's helper as a Work role command runs (IMPL-085, D-195 item 12): the
// same no-shell runner in the helper's folder, which "workcore doc" is told it may write, with the helper's session area as the area
// of the turn, and without the desktop scope of a protected turn.
func (e Executor) RunSkillPersonalRole(ctx context.Context, folder, turnDir string, tool orchv1.PersonalRoleTool, values map[string]string) (workruntime.ToolRun, error) {
	ctx = workruntime.WithToolPlace(ctx, workruntime.ToolPlace{Folder: folder, Mode: workbridgev1.WorkspaceWrite, TurnDir: turnDir})
	return e.RunPersonalRole(ctx, folder, tool, values)
}

// RunPersonalRoleImage runs an explicitly versioned personal role command and decodes its bounded PNG JSON envelope. The command
// must exit cleanly, stop its process group and stay within both the stdout and decoded-image limits before the image is returned.
func (Executor) RunPersonalRoleImage(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (PersonalRoleImageRun, error) {
	validated, err := personalRoleWorkTool(tool)
	if err != nil {
		return PersonalRoleImageRun{}, err
	}
	if validated.ImageOutputVersion != workrole.ToolImageOutputVersionPNGBase64V1 {
		return PersonalRoleImageRun{}, errors.New("personal role tool does not declare the supported image output version")
	}
	if _, protected := personalupdate.DesktopRoleScopeFrom(ctx); protected {
		template, err := validated.Argv()
		if err != nil || !clisupport.IsManagedDesktopImageRole(template) {
			return PersonalRoleImageRun{}, workruntime.ErrToolCommand
		}
	}
	result, err := (Executor{}).RunImageOutput(ctx, dir, validated, values, workruntime.ToolRunTimeout)
	if err != nil {
		return PersonalRoleImageRun{}, err
	}
	return PersonalRoleImageRun{
		ExitCode: result.ExitCode, Truncated: result.Truncated, TimedOut: result.TimedOut,
		StopFailed: result.StopFailed, StopUnproven: result.StopUnproven, Code: result.Code, Message: result.Message,
		ImageMIMEType: result.ImageMIMEType, ImageData: result.ImageData,
	}, nil
}

// RunImageOutput executes a Work role tool that declares the PNG image-output protocol and returns its bytes apart from text output.
func (Executor) RunImageOutput(ctx context.Context, dir string, tool workrole.Tool, values map[string]string, timeout time.Duration) (workruntime.ToolImageRun, error) {
	validatedTools, err := workrole.ValidateTools([]workrole.Tool{tool})
	if err != nil {
		return workruntime.ToolImageRun{}, err
	}
	validated := validatedTools[0]
	if validated.ImageOutputVersion != workrole.ToolImageOutputVersionPNGBase64V1 {
		return workruntime.ToolImageRun{}, errors.New("role tool does not declare the supported image output version")
	}
	template, err := validated.Argv()
	if err != nil {
		return workruntime.ToolImageRun{}, fmt.Errorf("the command of tool %q is not valid: %w", tool.Name, err)
	}
	declared := make([]roletoolexec.Argument, 0, len(validated.Arguments))
	for _, argument := range validated.Arguments {
		declared = append(declared, roletoolexec.Argument{Name: argument.Name, Required: argument.Required})
	}
	argv, err := roletoolexec.Argv(template, declared, values)
	if errors.Is(err, roletoolexec.ErrArgument) {
		return workruntime.ToolImageRun{}, fmt.Errorf("%w: %w", workruntime.ErrToolArguments, err)
	}
	if err != nil {
		return workruntime.ToolImageRun{}, err
	}
	res, err := roletoolexec.RunImageOutputWithEnv(ctx, dir, argv, toolEnv(ctx), timeout)
	if errors.Is(err, roletoolexec.ErrSelfCommand) {
		return workruntime.ToolImageRun{}, fmt.Errorf("%w: %w", workruntime.ErrToolCommand, err)
	}
	if err != nil {
		return workruntime.ToolImageRun{}, err
	}
	out := workruntime.ToolImageRun{
		ExitCode: res.ExitCode, Truncated: res.Truncated, TimedOut: res.TimedOut,
		Leftover: res.Leftover, StopFailed: res.StopFailed, StopUnproven: res.StopUnproven,
	}
	if out.TimedOut {
		out.Code = "image_capture_stopped"
		out.Message = "The image tool did not finish before its time limit."
		return out, nil
	}
	if out.StopFailed || out.StopUnproven {
		out.Code = "image_process_not_stopped"
		out.Message = "The image tool process could not be confirmed stopped."
		return out, nil
	}
	if out.ExitCode != 0 || out.Leftover {
		out.Code = "image_capture_failed"
		out.Message = "The image tool did not complete successfully."
		return out, nil
	}
	if out.Truncated {
		out.Code = "image_result_too_large"
		out.Message = "The image tool result exceeded its output limit."
		return out, nil
	}
	data, err := decodePNGEnvelope(res.Stdout)
	if err != nil {
		out.Code = "image_result_invalid"
		out.Message = "The image tool did not return a valid PNG result."
		return out, nil
	}
	out.ImageMIMEType, out.ImageData = "image/png", data
	return out, nil
}

func decodePNGEnvelope(raw string) ([]byte, error) {
	if raw == "" || len(raw) > roletoolexec.MaxImageOutputBytes {
		return nil, errors.New("roletoolrun: PNG envelope exceeds its output bound")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil, errors.New("roletoolrun: PNG envelope is not an object")
	}
	var mimeType, encoded string
	seen := make(map[string]bool, 2)
	for decoder.More() {
		keyToken, tokenErr := decoder.Token()
		key, ok := keyToken.(string)
		if tokenErr != nil || !ok || seen[key] {
			return nil, errors.New("roletoolrun: PNG envelope has a duplicate or invalid field")
		}
		seen[key] = true
		switch key {
		case "mimeType":
			err = decoder.Decode(&mimeType)
		case "data":
			err = decoder.Decode(&encoded)
		default:
			return nil, errors.New("roletoolrun: PNG envelope has an unknown field")
		}
		if err != nil {
			return nil, errors.New("roletoolrun: PNG envelope field has the wrong type")
		}
	}
	last, err := decoder.Token()
	if err != nil || last != json.Delim('}') || !seen["mimeType"] || !seen["data"] || mimeType != "image/png" {
		return nil, errors.New("roletoolrun: PNG envelope is incomplete or has an unsupported MIME type")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("roletoolrun: PNG envelope has trailing data")
	}
	maxEncoded := base64.StdEncoding.EncodedLen(int(attachment.MaxImageBytes))
	if encoded == "" || len(encoded) > maxEncoded || len(encoded)%4 != 0 || strings.ContainsAny(encoded, " \t\r\n") {
		return nil, errors.New("roletoolrun: PNG base64 is empty or exceeds its bound")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) == 0 || int64(len(data)) > attachment.MaxImageBytes {
		return nil, errors.New("roletoolrun: PNG base64 is invalid or exceeds its decoded bound")
	}
	if http.DetectContentType(data[:min(len(data), 512)]) != "image/png" {
		return nil, errors.New("roletoolrun: image bytes are not PNG")
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > personalRoleImagePixelsMax {
		return nil, errors.New("roletoolrun: PNG dimensions are invalid or too large")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return nil, errors.New("roletoolrun: PNG data is incomplete or invalid")
	}
	return data, nil
}

// PersonalRoleFingerprint returns the canonical Work role fingerprint for a frozen Messenger role tool.
func PersonalRoleFingerprint(tool orchv1.PersonalRoleTool) (string, error) {
	validated, err := personalRoleWorkTool(tool)
	if err != nil {
		return "", err
	}
	return validated.Fingerprint(), nil
}

func personalRoleWorkTool(tool orchv1.PersonalRoleTool) (workrole.Tool, error) {
	coreTool := workrole.Tool{
		Name: tool.Name, Purpose: tool.Purpose, WhenToUse: tool.WhenToUse, Command: tool.Command, ChangesState: tool.ChangesState,
		ChecksResult: tool.ChecksResult, ChecksBatch: tool.ChecksBatch,
		ImageOutputVersion: tool.ImageOutputVersion, Variables: tool.Variables,
		Arguments: make([]workrole.ToolArgument, 0, len(tool.Arguments)),
	}
	for _, argument := range tool.Arguments {
		coreTool.Arguments = append(coreTool.Arguments, workrole.ToolArgument{Name: argument.Name, Description: argument.Description, Required: argument.Required})
	}
	validated, err := workrole.ValidateTools([]workrole.Tool{coreTool})
	if err != nil {
		return workrole.Tool{}, err
	}
	return validated[0], nil
}

func protectedRoleCommand(argv []string, observeOnly bool) bool {
	if _, signed := clisupport.MatchManagedDesktopRole(argv); signed || clisupport.IsDesktopObservationCommand(argv) {
		return true
	}
	return !observeOnly && clisupport.IsBreansDesktopCommand(argv)
}
