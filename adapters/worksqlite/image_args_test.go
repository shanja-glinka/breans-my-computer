package worksqlite_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// storedBytes is every byte the work core keeps on disk: the database and its journals.
func storedBytes(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		all.Write(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// TestImageDataOfAnImageTurnNeverReachesTheWorkStore (IMPL-073 E9, D-156 point 6): the handoff a turn that could see a screenshot prepares with
// work_prepare is staged by the work core before the CLI ends and committed with its result. The host cleans the decoded arguments of such a turn
// (orch.SanitizeImageJSON, as hostworker withoutImageArgs applies it) before it forwards them, so neither the staged row nor the committed handoff
// holds the one-pixel PNG, however the agent escaped it; without the cleaning the store would keep it (the control).
func TestImageDataOfAnImageTurnNeverReachesTheWorkStore(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	pixel := base64.StdEncoding.EncodeToString(buf.Bytes())
	const sha512 = "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e"
	for _, clean := range []bool{false, true} {
		r := newNativeRig(t, (*worksqlite.Store).SetHandoff)
		action, err := json.Marshal(workbridgev1.Action{Action: workbridgev1.ActionContinue, Handoff: &workbridgev1.ActionHandoff{
			Done: "read the chat; screenshot data:image/png;base64," + pixel, Next: "answer; digest " + sha512, Remaining: pixel,
		}})
		if err != nil {
			t.Fatal(err)
		}
		args, err := json.Marshal(workskillv1.PrepareArgs{RequestID: "prepare-1", Action: action})
		if err != nil {
			t.Fatal(err)
		}
		// The agent escaped the URL as JSON lets it: d\u0061ta:image\u002fpng.
		args = bytes.ReplaceAll(args, []byte("data:image/"), []byte(`d\u0061ta:image\u002f`))
		if clean {
			args, _, err = orch.SanitizeImageJSON(args)
			if err != nil {
				t.Fatal(err)
			}
		}
		staged, err := r.skills.Call(context.Background(), r.binding, workskillv1.Call{RequestID: "prepare-1", Operation: workskillv1.OperationPrepare, Args: args})
		if err != nil || staged.Status != workskillv1.StatusPending {
			t.Fatalf("clean=%t: prepare = %+v, %v", clean, staged, err)
		}
		holds := func() bool {
			s := storedBytes(t, r.dir)
			return strings.Contains(s, pixel[:24]) || strings.Contains(s, "ta:image")
		}
		if holds() == clean {
			t.Fatalf("clean=%t: the staged row holds the image: %t", clean, !clean)
		}
		if outcome := r.report(t, workstate.ExecutionSucceeded, "done", ""); !outcome.Recorded {
			t.Fatalf("clean=%t: the result was not recorded", clean)
		}
		if holds() == clean {
			t.Fatalf("clean=%t: the committed handoff holds the image: %t", clean, !clean)
		}
		if !clean {
			continue
		}
		var handoff string
		for _, a := range r.load(t).Attempts {
			if a.Handoff != nil {
				handoff = a.Handoff.Done + " | " + a.Handoff.Next + " | " + a.Handoff.Remaining
			}
		}
		if !strings.Contains(handoff, "read the chat; screenshot "+orch.ImageDataRemoved) || !strings.Contains(handoff, sha512) {
			t.Fatalf("the committed handoff = %q, want the text without the image and the digest kept", handoff)
		}
	}
}
