package hostworker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// ownerSkillsFixture is a computer with the skills of root scanned, and the keys of its skills by name.
func ownerSkillsFixture(t *testing.T, root string) (w *Worker, keys map[string]string) {
	t.Helper()
	local := localSkillsWithPermission(root)
	found, _ := local.scan(t.Context())
	keys = map[string]string{}
	for key, sk := range found {
		keys[sk.Name] = key
	}
	w = &Worker{cfg: Config{Personal: true}}
	w.UseLocalSkills(local)
	return w, keys
}

func personalAttempt() ports.Envelope {
	return ports.Envelope{Payload: ports.Payload{WorkAttempt: &workskillv1.AttemptRef{WorkID: "w", ExecutionRequestID: "r", Personal: true}}}
}

func readSkill(r *ownerSkillReads, key string) ports.WorkParticipantResponse {
	return r.OwnerSkills(context.Background(), ports.WorkOwnerSkillsCall{RequestID: "q", Action: "read", Skill: key})
}

// The bounds of an attempt hold when its calls run together, a refused read costs nothing and a repeated one is free.
func TestOwnerSkillsBoundsHoldForParallelReads(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ size, applied int }{"three skills": {100, 3}, "48 KB together": {20 << 10, 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for i := range 8 {
				writeSkill(t, filepath.Join(root, fmt.Sprint(i)), fmt.Sprintf("---\nname: s%d\n---\n", i)+strings.Repeat("x", tc.size))
			}
			writeSkill(t, filepath.Join(root, "big"), "---\nname: big\n---\n"+strings.Repeat("x", ownerSkillReadBytes))
			w, keys := ownerSkillsFixture(t, root)
			r := w.ownerSkillsFor(personalAttempt(), nil)
			if got := readSkill(r, keys["big"]); got.Code != codeSkillTooLarge {
				t.Fatalf("a text over the bound: %+v", got)
			}
			var mu sync.Mutex
			var wg sync.WaitGroup
			var given []string
			for i := range 8 {
				wg.Go(func() {
					key := keys[fmt.Sprintf("s%d", i)]
					got := readSkill(r, key)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case got.Status == "applied":
						given = append(given, key)
					case got.Code != codeSkillLimit:
						t.Errorf("refused with %+v", got)
					}
				})
			}
			wg.Wait()
			if len(given) != tc.applied {
				t.Fatalf("%d skills were read, want %d", len(given), tc.applied)
			}
			if got := readSkill(r, given[0]); got.Status != "applied" {
				t.Fatalf("a repeated read: %+v", got)
			}
		})
	}
}

// The copy of a skill never leaves the session and takes no link or secret with it, also when the participant put a link in the place of the
// copies; the end of the turn removes the copies alone.
func TestOwnerSkillsCopyStaysInTheSession(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	root, session, outside := filepath.Join(home, "skills"), filepath.Join(home, "run", "tools"), filepath.Join(home, "outside")
	dir := filepath.Join(root, "report")
	writeSkill(t, dir, "---\nname: report\n---\nRun make.sh.")
	writeSkill(t, filepath.Join(root, "swapped"), "---\nname: swapped\n---\nText.")
	writeSkill(t, outside, "---\nname: swapped\n---\nText.")
	for path, body := range map[string]string{filepath.Join(dir, "make.sh"): "echo ok", filepath.Join(dir, ".env"): "KEY=1", filepath.Join(session, "skills", "own.txt"): "kept"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	w, keys := ownerSkillsFixture(t, root)
	key := keys["report"]
	ws := &orch.WorkspaceProfile{Mode: "read", Session: session}
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }

	r := w.ownerSkillsFor(personalAttempt(), ws)
	got := readSkill(r, key)
	var data struct{ Folder, Trust, Text string }
	if err := json.Unmarshal(got.Data, &data); err != nil || data.Folder != filepath.Join(session, "skills", key) || data.Trust != skillNoteUntrusted || !strings.Contains(data.Text, "Run make.sh.") {
		t.Fatalf("read: %+v %v", got, err)
	}
	if !exists(filepath.Join(data.Folder, "make.sh")) || exists(filepath.Join(data.Folder, ".env")) || exists(filepath.Join(data.Folder, "link")) {
		t.Fatal("the copy holds a link or a secret, or lacks a file")
	}
	r.close(true)
	if exists(data.Folder) || !exists(filepath.Join(session, "skills", "own.txt")) || exists(filepath.Join(home, "run", ownerSkillStagingDir)) {
		t.Fatal("the end of the turn removes the copies and nothing else")
	}
	if got := readSkill(r, key); got.Code != codeSkillsUnavailable {
		t.Fatalf("a call after the end: %+v", got)
	}

	if err := os.RemoveAll(filepath.Join(session, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(session, "skills")); err != nil {
		t.Fatal(err)
	}
	r = w.ownerSkillsFor(personalAttempt(), ws)
	if got := readSkill(r, key); got.Status != "applied" || strings.Contains(string(got.Data), `"folder"`) || exists(filepath.Join(outside, key)) {
		t.Fatalf("a link in the place of the copies: %+v", got)
	}

	if err := os.RemoveAll(filepath.Join(root, "swapped")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "swapped")); err != nil {
		t.Fatal(err)
	}
	if got := readSkill(r, keys["swapped"]); got.Code != codeSkillNotFound {
		t.Fatalf("a skill folder swapped for a link out of the skill folders: %+v", got)
	}
}

// A computer with many skills answers with their number, and words find the skill, in another form of the word too.
func TestOwnerSkillsListFindsByWords(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for i := range 45 {
		writeSkill(t, filepath.Join(root, fmt.Sprint(i)), fmt.Sprintf("---\nname: tool-%d\ndescription: Готовит файл для отчёта\n---\n", i))
	}
	writeSkill(t, filepath.Join(root, "client"), "---\nname: Отчёт для клиента\ndescription: "+strings.Repeat("д", 300)+"\n---\n")
	w, keys := ownerSkillsFixture(t, root)
	r := w.ownerSkillsFor(personalAttempt(), nil)
	list := func(words string) (out struct {
		Total  int
		Skills []struct{ Skill, Description string }
	},
	) {
		got := r.OwnerSkills(t.Context(), ports.WorkOwnerSkillsCall{Action: "list", Words: words})
		if err := json.Unmarshal(got.Data, &out); err != nil {
			t.Fatalf("%+v: %v", got, err)
		}
		return out
	}
	if all := list(""); all.Total != 46 || len(all.Skills) != 0 {
		t.Fatalf("every skill of many: %+v", all)
	}
	found := list("отчет клиенту")
	if len(found.Skills) != ownerSkillsMatched || found.Skills[0].Skill != keys["Отчёт для клиента"] || len([]rune(found.Skills[0].Description)) != ownerSkillDescriptionRunes {
		t.Fatalf("found: %+v", found)
	}
	unscanned := &Worker{cfg: Config{Personal: true}}
	unscanned.UseLocalSkills(NewLocalSkills(LocalSkillsConfig{}))
	if got := unscanned.ownerSkillsFor(personalAttempt(), nil).OwnerSkills(t.Context(), ports.WorkOwnerSkillsCall{Action: "list"}); got.Code != codeSkillsUnavailable {
		t.Fatalf("before the first scan: %+v", got)
	}
}
