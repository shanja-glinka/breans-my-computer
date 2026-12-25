package workruntime

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"maps"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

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
