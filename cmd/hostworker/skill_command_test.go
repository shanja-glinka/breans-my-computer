package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// TestSkillCommandWritesTheWorkbookInTheHelperFolder runs the Excel command of the library skill for documents and tables exactly as a
// computer task's helper runs it (IMPL-085 review F02): the frozen command through the host's role runner with the helper's folder
// as the place "workcore doc" may write. The same runner reopens the actual workbook and verifies the cells the owner needs.
func TestSkillCommandWritesTheWorkbookInTheHelperFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the program of this computer")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no Go toolchain to build the program of this computer")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatal(err)
	}
	// The runner starts "workcore" from beside the running program, never from PATH (D-179 item 2).
	workcore := filepath.Join(filepath.Dir(self), "workcore")
	build := exec.Command(goTool, "build", "-o", workcore, "./cmd/workcore")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build workcore: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = os.Remove(workcore) })

	raw, err := os.ReadFile("../../shared/assemblies/library/skills/office-docs.tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var tools []workrole.Tool
	if err := json.Unmarshal(raw, &tools); err != nil {
		t.Fatal(err)
	}
	frozen := make(map[string]orchv1.PersonalRoleTool)
	for _, tool := range tools {
		if tool.Name != "doc_from_table" && tool.Name != "doc_read" {
			continue
		}
		command := orchv1.PersonalRoleTool{
			Name: tool.Name, Purpose: tool.Purpose, WhenToUse: tool.WhenToUse, Command: tool.Command, ChangesState: tool.ChangesState,
			SkillRef: "skill:0b1c2d3e-0000-4000-8000-000000000001",
		}
		for _, a := range tool.Arguments {
			command.Arguments = append(command.Arguments, orchv1.PersonalRoleToolArgument{Name: a.Name, Required: a.Required})
		}
		frozen[tool.Name] = command
	}
	if len(frozen) != 2 {
		t.Fatal("office-docs needs doc_from_table and doc_read")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, turnDir := filepath.Join(root, "files"), filepath.Join(root, "tools")
	for _, dir := range []string{filepath.Join(folder, "out"), turnDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, "week.csv"), []byte("День,Сумма\nПонедельник,120\nВторник,80.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := (personalRoleRunner{}).RunSkillPersonalRole(t.Context(), folder, turnDir, frozen["doc_from_table"], map[string]string{"source": "week.csv", "output": "out/week.xlsx"})
	if err != nil || result.ExitCode != 0 || result.Code != "" {
		t.Fatalf("doc_from_table: %+v %v", result, err)
	}
	book, err := os.ReadFile(filepath.Join(folder, "out", "week.xlsx"))
	if err != nil || !bytes.HasPrefix(book, []byte("PK")) {
		t.Fatalf("no workbook in the helper's out folder: %v (output %q)", err, result.Output)
	}
	read, err := (personalRoleRunner{}).RunSkillPersonalRole(t.Context(), folder, turnDir, frozen["doc_read"], map[string]string{"path": "out/week.xlsx"})
	if err != nil || read.ExitCode != 0 || read.Code != "" || read.Truncated {
		t.Fatalf("reopen workbook: %+v %v", read, err)
	}
	for _, row := range []string{
		"[строка 1] A1: День | B1: Сумма",
		"[строка 2] A2: Понедельник | B2: 120",
		"[строка 3] A3: Вторник | B3: 80.5",
	} {
		if !strings.Contains("\n"+read.Output+"\n", "\n"+row+"\n") {
			t.Fatalf("missing exact row %q in workbook: %q", row, read.Output)
		}
	}
}
