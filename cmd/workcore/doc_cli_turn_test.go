package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
)

// TestDocNamesANewFileOfTheTurnAreaAsTheComputerNamesTheArea is D-179 items 3 and 6 for a role that may not change the folder: the
// area of the turn comes in the form the computer wrote it (here through a linked directory, as /var is on macOS); a file a person
// attached is read by the full path the agent was shown, a new file is created in the area, and the command names it by a full
// path under the area in that same form, the path the outbound files of the computer take (inside the session folder of the turn).
func TestDocNamesANewFileOfTheTurnAreaAsTheComputerNamesTheArea(t *testing.T) {
	r := newDocRig(t)
	link := filepath.Join(filepath.Dir(r.turn), "via")
	if err := os.Symlink(filepath.Dir(r.turn), link); err != nil {
		t.Fatal(err)
	}
	shownArea := filepath.Join(link, filepath.Base(r.turn))
	data, _, err := officedoc.DocxFromMarkdown("# Договор\n\nСторона: {{сторона}}\n")
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.turn, "attachments", "f-1-договор.docx"), data)
	r.put(t, filepath.Join(r.turn, "attachments", "f-2-итог.md"), []byte("# Итог\n"))
	for _, mode := range []string{"read", "none"} {
		vars := map[string]string{roletoolexec.EnvFolderMode: mode, roletoolexec.EnvWorkFolder: r.folder, roletoolexec.EnvTurnDir: shownArea}
		env := docEnv{lookup: func(k string) (string, bool) { v, ok := vars[k]; return v, ok }, getwd: func() (string, error) { return r.outside, nil }}
		attached := filepath.Join(shownArea, "attachments", "f-1-договор.docx")
		if code, out, errOut := doc(env, "read", attached); code != exitOK || !strings.Contains(out, "Стор") {
			t.Fatalf("%s: the attached file by its full path: %d %s %s", mode, code, out, errOut)
		}
		target := filepath.Join(shownArea, "итог-"+mode+".docx")
		code, out, errOut := doc(env, "from-text", filepath.Join(shownArea, "attachments", "f-2-итог.md"), target)
		if code != exitOK || !strings.Contains(out, "Создан файл: "+target+"\n") {
			t.Fatalf("%s: the new file of the turn: %d %q %s", mode, code, out, errOut)
		}
		if !strings.HasPrefix(target, shownArea+string(filepath.Separator)) {
			t.Fatalf("%s: %s is not under the area %s", mode, target, shownArea)
		}
		if _, err := os.Stat(filepath.Join(r.turn, "итог-"+mode+".docx")); err != nil {
			t.Fatalf("%s: the file is not in the area: %v", mode, err)
		}
		// A relative path of a role that may read the folder tells it where to create the file, in the form the computer gave the
		// area; a role without the folder names the files of its area from the root of the area, and the new file is named so too.
		if mode == "read" {
			if code, _, errOut := doc(env, "from-text", attached, "новый.docx"); code != exitRefused || !strings.Contains(errOut, "("+shownArea+")") {
				t.Fatalf("%s: a relative path: %d %s", mode, code, errOut)
			}
			continue
		}
		if code, out, errOut := doc(env, "from-text", "attachments/f-2-итог.md", "новый.docx"); code != exitOK || !strings.Contains(out, "Создан файл: "+filepath.Join(shownArea, "новый.docx")+"\n") {
			t.Fatalf("%s: a relative path in the area: %d %q %s", mode, code, out, errOut)
		}
	}
}
