package workruntime

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	selectionScale   = 1000
	maxCapturePixels = 16_000_000
)

var errInvalidDesktopSelection = errors.New("the selected window region could not be prepared as a PNG")

type desktopSelectionWriter interface {
	WriteDesktopSelection(ctx context.Context, turnDir, name string, data []byte) error
}

func desktopSelectionAttempt(state work.State, attempt work.Attempt) bool {
	// A screenshot goes to the owner only from the owner's own assignment itself, not from a part handed out under it.
	item, found := state.Item(attempt.ItemID)
	return state.Work.FilesOut && attempt.ParticipantID == state.Work.RepresentativeID && found && item.ParentID == "" &&
		ownerAskedWorkTask(state, attempt)
}

func ownerAskedWorkTask(state work.State, attempt work.Attempt) bool {
	// A part handed out under the owner's assignment serves that assignment: its root carries the owner's message (D-187 item 2).
	item, found := ownerRootItem(state, attempt.ItemID)
	if !found {
		return false
	}
	return slices.ContainsFunc(state.Messages, func(source work.Message) bool {
		return source.ID == item.SourceMessageID && source.AuthorID == state.Work.OwnerID && source.ItemID == item.ID && !source.NeedsClarification
	})
}

// The role's ordinary image tool is a separate permission. A selection invokes
// exactly that signed capture wrapper and never offers its raw image as a file.
func (uc *RoleToolCalls) shareDesktopSelection(ctx context.Context, state work.State, at attemptRole, share workstate.StoredTool, tools []workstate.StoredTool, dir, turnDir string, args map[string]string, record func(string) error) (workskillv1.ToolResponse, error) {
	response := workskillv1.ToolResponse{}
	refuse := func(outcome, code, message string) (workskillv1.ToolResponse, error) {
		return refuseTool(response, code, message), record(outcome)
	}
	argv, err := share.Tool.Argv()
	if err != nil || !attachment.IsDesktopSelectionCommand(argv) || share.Tool.ImageOutputVersion != 0 || !share.Tool.ChangesState ||
		!at.CanShareView || turnDir == "" || !uc.ownerAudience(ctx, state.Work.ID, true) {
		return refuse(toolOutcomeRefused, workskillv1.CodeToolRefused, "a selected screenshot requires the owner's private Work and an active assignment with file output")
	}
	selection, valid := desktopSelectionBounds(args)
	if !valid {
		return refuse(toolOutcomeArguments, workskillv1.CodeToolArguments, "choose a fresh window and a smaller region in thousandths of the window")
	}
	imageExec, ok := uc.exec.(ImageToolExecutor)
	writer, canWrite := uc.exec.(desktopSelectionWriter)
	capture, found := desktopSelectionCapture(tools, state.Work.OwnerID)
	if !ok || !canWrite || !found {
		return refuse(toolOutcomeNotStarted, workskillv1.CodeToolUnavailable, "the signed window capture tool is unavailable for this role")
	}
	permission, err := permit(ctx, uc.tools, uc.consent, state.Work.OwnerID, capture)
	if err != nil {
		return response, err
	}
	if permission != toolPermitted {
		outcome, code, message := permission.refusal("the owner refused window capture on this computer")
		return refuse(outcome, code, message)
	}
	run, err := imageExec.RunImageOutput(ctx, dir, capture.Tool, map[string]string{"window": args["window"]}, ToolRunTimeout)
	if run.TimedOut {
		return refuse(toolOutcomeTimedOut, workskillv1.CodeToolUnavailable, "window capture timed out")
	}
	if err != nil || run.ExitCode != 0 || run.Code != "" || run.Truncated || run.StopFailed || run.StopUnproven || run.ImageMIMEType != "image/png" {
		return refuse(toolOutcomeFailed, workskillv1.CodeToolUnavailable, "the selected window could not be captured")
	}
	data, err := cropDesktopSelection(run.ImageData, selection)
	if err != nil {
		return refuse(toolOutcomeFailed, workskillv1.CodeToolUnavailable, err.Error())
	}
	if !uc.ownerAudience(ctx, state.Work.ID, true) {
		return refuse(toolOutcomeRefused, workskillv1.CodeToolRefused, "the Work audience changed during capture")
	}
	identity := newReceiptID()
	if identity == "" {
		return response, errors.New("generate desktop selection file id")
	}
	name := attachment.DesktopSelectionPrefix + identity + ".png"
	if err := writer.WriteDesktopSelection(ctx, turnDir, name, data); err != nil {
		return refuse(toolOutcomeFailed, workskillv1.CodeToolUnavailable, "the selected screenshot could not be written to the turn folder")
	}
	path := filepath.Join(turnDir, name)
	if err := record(toolOutcomeOK); err != nil {
		_ = os.Remove(path)
		return response, err
	}
	file := mustJSON(struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}{Path: path, Name: name})
	return workskillv1.ToolResponse{
		Status: workskillv1.StatusApplied, Effect: workskillv1.EffectCommitted,
		Data: workskillv1.ToolOutcome{ExitCode: 0, Output: string(file)}.Encode(),
	}, nil
}

func desktopSelectionCapture(tools []workstate.StoredTool, ownerID string) (workstate.StoredTool, bool) {
	for _, candidate := range tools {
		if candidate.Tool.Name != "desktop_image" || candidate.OwnerID != ownerID || candidate.Tool.ChangesState ||
			candidate.Tool.ImageOutputVersion != workrole.ToolImageOutputVersionPNGBase64V1 {
			continue
		}
		argv, err := candidate.Tool.Argv()
		if err == nil && clisupport.IsManagedDesktopImageRole(argv) {
			return candidate, true
		}
	}
	return workstate.StoredTool{}, false
}

func desktopSelectionBounds(args map[string]string) (image.Rectangle, bool) {
	if len(args) != 5 || args["window"] == "" || len(args["window"]) > 64 {
		return image.Rectangle{}, false
	}
	var values [4]int
	for i, key := range []string{"x", "y", "width", "height"} {
		value, err := strconv.ParseUint(args[key], 10, 10)
		if err != nil || value > selectionScale {
			return image.Rectangle{}, false
		}
		values[i] = int(value)
	}
	x, y, width, height := values[0], values[1], values[2], values[3]
	if width == 0 || height == 0 || x+width > selectionScale || y+height > selectionScale ||
		width == selectionScale && height == selectionScale {
		return image.Rectangle{}, false
	}
	return image.Rect(x, y, x+width, y+height), true
}

func cropDesktopSelection(raw []byte, selection image.Rectangle) ([]byte, error) {
	if len(raw) > workskillv1.MaxToolImageBytes {
		return nil, errInvalidDesktopSelection
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxCapturePixels/cfg.Height {
		return nil, errInvalidDesktopSelection
	}
	minX := (selection.Min.X*cfg.Width + selectionScale - 1) / selectionScale
	minY := (selection.Min.Y*cfg.Height + selectionScale - 1) / selectionScale
	maxX, maxY := selection.Max.X*cfg.Width/selectionScale, selection.Max.Y*cfg.Height/selectionScale
	if minX >= maxX || minY >= maxY || (minX == 0 && minY == 0 && maxX == cfg.Width && maxY == cfg.Height) {
		return nil, errInvalidDesktopSelection
	}
	region := image.Rect(minX, minY, maxX, maxY)
	source, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidDesktopSelection
	}
	selected := image.NewNRGBA(image.Rect(0, 0, region.Dx(), region.Dy()))
	draw.Draw(selected, selected.Bounds(), source, region.Min, draw.Src)
	var output bytes.Buffer
	if err := png.Encode(&output, selected); err != nil || output.Len() > workskillv1.MaxToolImageBytes {
		return nil, errInvalidDesktopSelection
	}
	return output.Bytes(), nil
}
