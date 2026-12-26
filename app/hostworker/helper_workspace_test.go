package hostworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

const helperSkillRef = "skill:0b1c2d3e-0000-4000-8000-000000000001"

// The proof of a skill read comes only from the thread's own record: a model that writes it, or names a skill it did not read, is told
// what to do instead.
func TestWithSkillReadsAddsOnlyTheThreadsOwnProofs(t *testing.T) {
	proof := loopv1.SkillReadProof{Ref: helperSkillRef, CommandIDs: []string{"cmd-1"}, ActionKey: "thread:turn:read"}
	s := &loopSession{st: loopState{SkillReads: []loopv1.SkillReadProof{proof}}}
	req := loopv1.ActRequest{Tool: loopv1.ToolComputerTask, Arguments: json.RawMessage(`{"op":"start","goal":"excel","skills":["` + helperSkillRef + `"]}`)}
	if refusal := s.withSkillReads(&req); refusal != "" {
		t.Fatalf("read skill refused: %s", refusal)
	}
	var args loopv1.ComputerTaskArgs
	if err := json.Unmarshal(req.Arguments, &args); err != nil || len(args.SkillReads) != 1 || args.SkillReads[0].ActionKey != proof.ActionKey || args.Validate() != nil {
		t.Fatalf("proof not added: %s %v", req.Arguments, err)
	}
	unread := loopv1.ActRequest{Tool: loopv1.ToolComputerTask, Arguments: json.RawMessage(`{"op":"start","goal":"excel","skills":["pc:0123456789abcdef01234567"]}`)}
	if refusal := s.withSkillReads(&unread); !strings.Contains(refusal, "skill_read") {
		t.Fatalf("unread skill: %q", refusal)
	}
	forged := loopv1.ActRequest{Tool: loopv1.ToolComputerTask, Arguments: json.RawMessage(`{"op":"start","goal":"excel","skills":["` + helperSkillRef + `"],"skillReads":[]}`)}
	if refusal := s.withSkillReads(&forged); refusal == "" {
		t.Fatal("a model-written proof was accepted")
	}
	plain := loopv1.ActRequest{Tool: loopv1.ToolComputerTask, Arguments: json.RawMessage(`{"op":"start","goal":"excel"}`)}
	if refusal := s.withSkillReads(&plain); refusal != "" || string(plain.Arguments) != `{"op":"start","goal":"excel"}` {
		t.Fatalf("a start without skills changed: %q %s", refusal, plain.Arguments)
	}
}

// What the helper leaves in out goes to the owner within the limits; a larger file is kept on the computer with its place, in full and
// verified, never dropped; links are not followed, and an out folder that is a link is not read at all.
func TestCollectHelperFilesKeepsWhatDoesNotFit(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "files")
	out := filepath.Join(folder, "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(out, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	big := make([]byte, loopv1.HelperFileMaxBytes+1)
	for i := range big {
		big[i] = byte(i * 7)
	}
	write("a-week.xlsx", make([]byte, 2048))
	write("b-big.csv", big)
	write("c-empty.txt", nil)
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(out, "d-link")); err != nil {
		t.Fatal(err)
	}
	write("e-api_token.txt", []byte("secret"))
	w := &Worker{cfg: Config{StateRoot: filepath.Join(root, "state"), Now: time.Now}}
	full := helperRun{Files: loopv1.HelperFilesMax, FileBytes: loopv1.HelperFileMaxBytes}
	files, notes, keep := w.collectHelperFiles(t.Context(), "attempt-1", folder, full)
	if len(files) != 2 || keep {
		t.Fatalf("files: %+v keep=%v", files, keep)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "e-api_token.txt") || !strings.Contains(notes[0], "secret") {
		t.Fatalf("a file named as a secret is named with the cause: %q", notes)
	}
	// A sent file keeps a copy of its bytes on this computer, in case the server does not accept it (D-221 item 5).
	if got, err := os.ReadFile(files[0].CopyAt); err != nil || !bytes.Equal(got, files[0].Data) {
		t.Fatalf("copy of a sent file: %q %v", files[0].CopyAt, err)
	}
	if files[0].Name != "a-week.xlsx" || len(files[0].Data) != 2048 || files[0].KeptAt != "" {
		t.Fatalf("sent file: %+v", files[0])
	}
	kept := files[1]
	if kept.Name != "b-big.csv" || kept.Data != nil || kept.Size != loopv1.HelperFileMaxBytes+1 || !filepath.IsAbs(kept.KeptAt) {
		t.Fatalf("kept file: %+v", kept)
	}
	if got, err := os.ReadFile(kept.KeptAt); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("kept file is not the whole file: %v", err)
	}

	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "private.txt"), []byte("not the helper's"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "linked")
	if err := os.MkdirAll(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(linked, "out")); err != nil {
		t.Fatal(err)
	}
	if files, _, _ := w.collectHelperFiles(t.Context(), "attempt-2", linked, full); len(files) != 0 {
		t.Fatalf("an out folder that is a link was read: %+v", files)
	}
}

// A helper's model never names files: whatever it wrote under "files" is dropped, and a plain-text report still carries the files the
// computer collected, in the host-owned field (IMPL-085 review F06).
func TestWithHelperFilesIsHostOwnedWhateverTheReport(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "files")
	if err := os.MkdirAll(filepath.Join(folder, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "out", "week.xlsx"), []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Worker{cfg: Config{StateRoot: filepath.Join(root, "state"), Now: time.Now}}
	if err := w.saveHelperRun("attempt-1", helperRun{Files: loopv1.HelperFilesMax, FileBytes: loopv1.HelperFileMaxBytes}); err != nil {
		t.Fatal(err)
	}
	plain := ports.TurnResult{Output: json.RawMessage("null"), RawText: "Готово: таблица в out/week.xlsx"}
	got, keep := w.withHelperFiles(t.Context(), "attempt-1", folder, plain, nil)
	var files []helperFile
	var output struct {
		Reply string          `json:"reply"`
		Files json.RawMessage `json:"files"`
	}
	if keep || json.Unmarshal(got.Files, &files) != nil || len(files) != 1 || files[0].Name != "week.xlsx" ||
		json.Unmarshal(got.Output, &output) != nil || output.Reply != plain.RawText || output.Files != nil {
		t.Fatalf("plain report: %s %s keep=%v", got.Output, got.Files, keep)
	}
	if _, err := os.Stat(w.helperRunPath("attempt-1")); !os.IsNotExist(err) {
		t.Fatalf("the record of the run is removed with its result: %v", err)
	}
	// The same report reaches the owner when the helper left no file, with a working folder and without one: a changed price list is done work.
	for i, at := range []string{t.TempDir(), ""} {
		attempt := "attempt-text-" + string(rune('a'+i))
		if err := w.saveHelperRun(attempt, helperRun{Files: loopv1.HelperFilesMax, FileBytes: loopv1.HelperFileMaxBytes}); err != nil {
			t.Fatal(err)
		}
		got, _ = w.withHelperFiles(t.Context(), attempt, at, plain, nil)
		output.Reply = ""
		if json.Unmarshal(got.Output, &output) != nil || output.Reply != plain.RawText || string(got.Files) != "[]" {
			t.Fatalf("plain report without files: %s %s", got.Output, got.Files)
		}
	}
	// A reply that is null or blank is a missing one: the files still go, under a reply Messenger accepts (IMPL-085 review N06).
	for i, report := range []string{`{"reply":null}`, `{"reply":"  \n"}`} {
		attempt := "attempt-null-" + string(rune('a'+i))
		if err := w.saveHelperRun(attempt, helperRun{Files: loopv1.HelperFilesMax, FileBytes: loopv1.HelperFileMaxBytes}); err != nil {
			t.Fatal(err)
		}
		got, _ = w.withHelperFiles(t.Context(), attempt, folder, ports.TurnResult{Output: json.RawMessage(report), RawText: report}, nil)
		files, output.Reply = nil, ""
		if json.Unmarshal(got.Files, &files) != nil || len(files) != 1 || files[0].Name != "week.xlsx" ||
			json.Unmarshal(got.Output, &output) != nil || strings.TrimSpace(output.Reply) == "" || strings.Contains(output.Reply, "reply") {
			t.Fatalf("report %s: %s %s", report, got.Output, got.Files)
		}
	}
	// Any spelling of the key is dropped, and the host field is set also when it names nothing (IMPL-085 review N01).
	for _, key := range []string{"files", "Files", "FILES"} {
		forged := ports.TurnResult{Output: json.RawMessage(`{"reply":"done","` + key + `":[{"name":"x.txt","keptAt":"/etc/passwd","size":1}]}`)}
		got, _ = w.withHelperFiles(t.Context(), "attempt-2", "", forged, nil)
		if string(got.Output) != `{"reply":"done"}` || string(got.Files) != "[]" {
			t.Fatalf("model-written %s survived: %s %s", key, got.Output, got.Files)
		}
	}
}

// A file of the result whose bytes are those of a copied skill file is not sent (IMPL-085 review F05); a file past Messenger's limit is
// kept on the computer, not sent into a refusal (review F06); a run without a record sends nothing and keeps every file.
func TestWithHelperFilesWithholdsSkillCopiesAndAppliesTheLimits(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "files")
	out := filepath.Join(folder, "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	skill := []byte("---\nname: xlsx\n---\nThe owner's private recipe.")
	for name, data := range map[string][]byte{"SKILL.md": skill, "big.csv": make([]byte, 2048), "week.xlsx": []byte("PK\x03\x04")} {
		if err := os.WriteFile(filepath.Join(out, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(skill)
	w := &Worker{cfg: Config{StateRoot: filepath.Join(root, "state"), Now: time.Now}}
	if err := w.saveHelperRun("attempt-1", helperRun{SkillFiles: []string{hex.EncodeToString(sum[:])}, Files: 5, FileBytes: 1024}); err != nil {
		t.Fatal(err)
	}
	got, keep := w.withHelperFiles(t.Context(), "attempt-1", folder, ports.TurnResult{Output: json.RawMessage(`{"reply":"Готово."}`)}, nil)
	var files []helperFile
	var output struct {
		Reply string `json:"reply"`
	}
	if keep || json.Unmarshal(got.Files, &files) != nil || json.Unmarshal(got.Output, &output) != nil {
		t.Fatalf("result: %s %s keep=%v", got.Output, got.Files, keep)
	}
	byName := map[string]helperFile{}
	for _, f := range files {
		byName[f.Name] = f
	}
	if _, ok := byName["SKILL.md"]; ok || !strings.Contains(output.Reply, "SKILL.md") || !strings.HasPrefix(output.Reply, "Готово.") {
		t.Fatalf("a copy of a skill file was sent or not explained: %+v %q", files, output.Reply)
	}
	if f := byName["big.csv"]; f.Data != nil || f.KeptAt == "" || f.Size != 2048 {
		t.Fatalf("a file past Messenger's limit is kept on the computer: %+v", f)
	}
	if f := byName["week.xlsx"]; string(f.Data) != "PK\x03\x04" {
		t.Fatalf("a file within the limits is sent: %+v", f)
	}

	if err := os.WriteFile(filepath.Join(out, "report.txt"), []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ = w.withHelperFiles(t.Context(), "attempt-2", folder, ports.TurnResult{Output: json.RawMessage(`{"reply":"Готово."}`)}, nil)
	files = nil
	if json.Unmarshal(got.Files, &files) != nil || len(files) == 0 || !strings.Contains(string(got.Output), "lost the record") {
		t.Fatalf("a run without a record: %s %s", got.Output, got.Files)
	}
	for _, f := range files {
		if f.Data != nil {
			t.Fatalf("a run without a record sent bytes: %+v", f)
		}
	}
}

func TestCopySkillTreeSkipsLinksSecretsAndVersionControl(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "skill")
	for name, body := range map[string]string{
		"SKILL.md": "# xlsx", "scripts/make.py": "print(1)", ".git/config": "[core]", ".env": "KEY=1", "keys/id_ed25519": "k", "auth.json": "{}",
		"api_token.txt": "t", "certs/server.pem": "p", ".ssh/config": "Host x",
	} {
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(src, "hosts")); err != nil {
		t.Fatal(err)
	}
	in, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close() //nolint:errcheck // test
	if _, err := copySkillTree(in, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "scripts", "make.py")); err != nil || string(b) != "print(1)" {
		t.Fatalf("skill file not copied: %v", err)
	}
	for _, name := range []string{"hosts", ".git", ".env", "keys/id_ed25519", "auth.json", "api_token.txt", "certs/server.pem", ".ssh"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Errorf("%s copied: %v", name, err)
		}
	}
}

// The helper gets a skill of this computer only while all its files are the ones the parent turn read (IMPL-085 review F08): a changed
// script refuses the copy as a changed SKILL.md does, a file named as a secret is outside the fingerprint, and a folder swapped for a
// link out of the skill folders is not opened.
func TestHelperSkillCopyIsBoundToTheFilesThatWereRead(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "skills")
	dir := filepath.Join(root, "xlsx")
	writeSkill(t, dir, "---\nname: xlsx\n---\nRun scripts/make.py.")
	script := filepath.Join(dir, "scripts", "make.py")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("print(1)"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := localSkillsWithPermission(root)
	found, _ := local.scan(context.Background())
	var key string
	for k := range found {
		key = k
	}
	tree, text, err := local.skillRevision(key)
	if err != nil || text != found[key].Digest || tree == text {
		t.Fatalf("revision: %q %q %v", tree, text, err)
	}
	w := &Worker{}
	w.UseLocalSkills(local)
	entry := key + ":" + strings.TrimPrefix(tree, "sha256:")
	dst := filepath.Join(t.TempDir(), "skills")
	note, copied := w.copyHelperSkills([]string{entry}, dst)
	if note != "" || len(copied) != 2 {
		t.Fatalf("the read files are copied: %q %v", note, copied)
	}
	if b, err := os.ReadFile(filepath.Join(dst, key, "scripts", "make.py")); err != nil || string(b) != "print(1)" {
		t.Fatalf("script copied: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("KEY=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, _, err := local.skillRevision(key); err != nil || again != tree {
		t.Fatalf("a file named as a secret is outside the fingerprint: %q %v", again, err)
	}
	if err := os.WriteFile(script, []byte("print(2)"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst2 := filepath.Join(t.TempDir(), "skills")
	if note, copied := w.copyHelperSkills([]string{entry}, dst2); !strings.Contains(note, "changed since they were read") || len(copied) != 0 {
		t.Fatalf("a changed script refuses the copy: %q %v", note, copied)
	}
	if _, err := os.Stat(filepath.Join(dst2, key)); !os.IsNotExist(err) {
		t.Fatalf("the refused copy is removed: %v", err)
	}
	outside := filepath.Join(home, "outside")
	writeSkill(t, outside, "---\nname: xlsx\n---\nRun scripts/make.py.")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if root, _, err := local.openSkill(key); err == nil {
		_ = root.Close()
		t.Fatal("a skill folder swapped for a link out of the skill folders was opened")
	}
}
