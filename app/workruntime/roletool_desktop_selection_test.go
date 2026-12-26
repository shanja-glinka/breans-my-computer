package workruntime

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"maps"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type selectionConsentExec struct {
	ToolExecutor
	runs int
}

func (e *selectionConsentExec) RunImageOutput(context.Context, string, workrole.Tool, map[string]string, time.Duration) (ToolImageRun, error) {
	e.runs++
	return ToolImageRun{ExitCode: 1}, nil
}

func (*selectionConsentExec) WriteDesktopSelection(context.Context, string, string, []byte) error {
	return errors.New("test image capture did not produce a file")
}

func TestDesktopSelectionChecksTheCaptureCommandsForeignConsent(t *testing.T) {
	// The computer-vision skill provides the exact capture wrapper accepted by the desktop command guard.
	const captureCommand = `node -e 'eval(require("zlib").brotliDecompressSync(Buffer.from("GxADIIzUYk2Z7uSnundaq1e6kxx/ojpdho4pBYgqhWXgnLoZDkCjg/ph0WQVdjxYpTodbIevhyOzXZruEsQihDylkwMWGCSTeUYQ73UkVronq/RrzGxyhCO0NIH95nK+YeAVeFnYuWg9+REGvMPa3z/MLCpFZIqclT7beVY3T4Uy2GFWfmfsfx6iMItlaayMIlznuAobMINhtwzasY6xrxCCwP0Bu0DWhdlnXheFMKAt10PEwtaqduC6pkFIKc0fkfPKZIAiOPYIACV6Wwsd9PaQ3Y8oftjoqxsnzBGv2KCxfFdUkmtSnbO2n9v7ehJRKw+DuhyzqGVcU3379nZx4oc67Y/763U6aMGCgB8+w28BWEprqbiNtuLKMhG0mj55QHGr/gLhejttj+7xsnW25s7cmsdRgTsAm8FbW904eduUvwNOUFYm1QKhNxIfSRqm7u6phEazTZH5EAgsPx+tooPQ0HJyPoJeAmaKLix7GUrg4TkCSYZsqzA082QaO3sxTMD0iSPjdK6OM01aOGFFLGB3GuyNdMrD0Aw=","base64")).toString())' {window} breans-managed-desktop-v1`
	capture := workrole.Tool{Name: "desktop_image", Command: captureCommand, ImageOutputVersion: workrole.ToolImageOutputVersionPNGBase64V1}
	stored := workstate.StoredTool{WorkID: "work", OwnerID: "owner", RoleKey: "assistant", Tool: capture, Digest: capture.Fingerprint(), Foreign: new(true)}
	share := workstate.StoredTool{Tool: workrole.Tool{
		Name: attachment.DesktopSelectionTool, Command: "workcore doc desktop-selection {window} {x} {y} {width} {height}", ChangesState: true,
	}}
	exec := &selectionConsentExec{}
	var decision string
	var lookups int
	uc := RoleToolCalls{tools: newMemTools(), exec: exec, audience: telegramWriteAudience{personal: true}}
	uc.WithRoleCommandConsent(commandConsentFunc(func(body workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
		lookups++
		if body.Digest != capture.Fingerprint() {
			t.Errorf("unexpected capture consent subject: %+v", body)
		}
		if decision == "offline" {
			return workbridgev1.RoleCommandResponse{}, errors.New("offline")
		}
		return workbridgev1.RoleCommandResponse{Foreign: true, Decision: decision}, nil
	}))
	dir := t.TempDir()
	args := map[string]string{"window": "7", "x": "250", "y": "200", "width": "500", "height": "600"}
	for i, tc := range []struct {
		decision, code, outcome string
		runs                    int
	}{
		{workbridgev1.RoleCommandPending, workskillv1.CodeToolRefused, toolOutcomeRefused, 0},
		{workbridgev1.RoleCommandRefused, workskillv1.CodeToolRefused, toolOutcomeRefused, 0},
		{"offline", workskillv1.CodeToolUnavailable, toolOutcomeNotStarted, 0},
		{workbridgev1.RoleCommandAllowed, workskillv1.CodeToolUnavailable, toolOutcomeFailed, 1},
	} {
		decision = tc.decision
		var recorded string
		out, err := uc.shareDesktopSelection(t.Context(), telegramWriteState(), attemptRole{CanShareView: true}, share, []workstate.StoredTool{stored}, dir, dir, args, func(outcome string) error {
			recorded = outcome
			return nil
		})
		if err != nil || out.Code != tc.code || exec.runs != tc.runs || recorded != tc.outcome || lookups != i+1 {
			t.Fatalf("decision %q: response %+v, %v, runs %d, lookups %d, journal %q", decision, out, err, exec.runs, lookups, recorded)
		}
	}
}

func TestDesktopSelectionReturnsOnlyTheChosenWindowPixels(t *testing.T) {
	args := map[string]string{"window": "7", "x": "250", "y": "200", "width": "500", "height": "600"}
	region, ok := desktopSelectionBounds(args)
	if !ok {
		t.Fatal("explicit selection refused")
	}
	window := image.NewNRGBA(image.Rect(0, 0, 40, 20))
	for y := range 20 {
		for x := range 40 {
			window.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), A: 255})
		}
	}
	var capture bytes.Buffer
	if err := png.Encode(&capture, window); err != nil {
		t.Fatal(err)
	}
	data, err := cropDesktopSelection(capture.Bytes(), region)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := png.Decode(bytes.NewReader(data))
	if err != nil || selected.Bounds() != image.Rect(0, 0, 20, 12) {
		t.Fatalf("selection dimensions: %v, %v", selected, err)
	}
	if color.NRGBAModel.Convert(selected.At(0, 0)) != window.NRGBAAt(10, 4) ||
		color.NRGBAModel.Convert(selected.At(19, 11)) != window.NRGBAAt(29, 15) {
		t.Fatal("selection contains pixels outside the requested source region")
	}
	for _, override := range []map[string]string{
		{"x": "0", "y": "0", "width": "1000", "height": "1000"},
		{"x": "999", "width": "2"},
		{"y": "-1"},
		{"width": "0"},
		{"window": ""},
		{"other": "argument"},
	} {
		bad := maps.Clone(args)
		maps.Copy(bad, override)
		if _, ok := desktopSelectionBounds(bad); ok {
			t.Errorf("unexpectedly accepted selection arguments %v", override)
		}
	}
	if _, err := cropDesktopSelection([]byte("broken capture"), region); err == nil {
		t.Fatal("invalid PNG accepted")
	}
	edge, err := cropDesktopSelection(capture.Bytes(), image.Rect(1, 1, 1000, 1000))
	if err != nil {
		t.Fatal(err)
	}
	nearFull, err := png.DecodeConfig(bytes.NewReader(edge))
	if err != nil || nearFull.Width != 39 || nearFull.Height != 19 {
		t.Fatalf("selection expanded beyond its partial-pixel edge: %v, %v", nearFull, err)
	}
}

func TestDesktopSelectionRequiresARepresentativeOwnerAssignmentWithFileOutput(t *testing.T) {
	state := work.State{
		Work: work.Work{OwnerID: "owner", FilesOut: true, RepresentativeID: "agent"},
		Items: []work.Item{
			{ID: "owner-root", Kind: work.ItemKindTask, SourceMessageID: "owner-message"},
			{ID: "child", ParentID: "owner-root", SourceMessageID: "owner-message"},
			{ID: "planned-root", Kind: work.ItemKindTask, SourceMessageID: "plan-message"},
		},
		Messages: []work.Message{
			{ID: "owner-message", AuthorID: "owner", ItemID: "owner-root"},
			{ID: "plan-message", AuthorID: "system", ItemID: "planned-root"},
		},
	}
	current := work.Attempt{ParticipantID: "agent", ItemID: "owner-root"}
	if !desktopSelectionAttempt(state, current) {
		t.Fatal("the representative of an owner assignment was refused")
	}
	if desktopSelectionAttempt(state, work.Attempt{ParticipantID: "another", ItemID: "owner-root"}) ||
		desktopSelectionAttempt(state, work.Attempt{ParticipantID: "agent", ItemID: "child"}) ||
		desktopSelectionAttempt(state, work.Attempt{ParticipantID: "agent", ItemID: "planned-root"}) {
		t.Fatal("a different participant, child assignment or scheduled system task could share a screenshot")
	}
	state.Work.FilesOut = false
	if desktopSelectionAttempt(state, current) {
		t.Fatal("file sharing bypassed the Work file-output setting")
	}
}
