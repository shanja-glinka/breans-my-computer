package workruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// docFolders is a store of work folders with one work.
type docFolders struct {
	path, mode string
	found      bool
	err        error
}

func (f docFolders) Folder(context.Context, string) (path, mode string, found bool, err error) {
	return f.path, f.mode, f.found, f.err
}

func writeDoc(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// TestRepoDocsReadsTheInstructionFilesOfTheFolder checks IMPL-070, D-127: the files are read by name in their order, a
// file is named without the folder path, and a long file is read only at its start with its whole size reported.
func TestRepoDocsReadsTheInstructionFilesOfTheFolder(t *testing.T) {
	dir := t.TempDir()
	writeDoc(t, dir, "CLAUDE.md", "\n@AGENTS.md\n")
	long := strings.Repeat("правило репозитория\n", 2000)
	writeDoc(t, dir, "AGENTS.md", long)
	writeDoc(t, dir, "README.md", "not an instruction file")
	docs := NewRepoDocs(docFolders{path: dir, mode: workbridgev1.WorkspaceWrite, found: true}).RepoDocs(context.Background(), "w")
	if len(docs) != 2 || docs[0].Path != "AGENTS.md" || docs[1].Path != "CLAUDE.md" {
		t.Fatalf("docs = %+v, want AGENTS.md then CLAUDE.md", docs)
	}
	if docs[0].Size != int64(len(long)) || len(docs[0].Text) > maxRepoDocRead || !strings.HasPrefix(docs[0].Text, "правило репозитория") {
		t.Errorf("the long file: size %d text %d bytes", docs[0].Size, len(docs[0].Text))
	}
	if docs[1].Text != "@AGENTS.md" || docs[1].Size != int64(len(docs[1].Text)) {
		t.Errorf("the short file = %+v, want its trimmed text read whole", docs[1])
	}
	for _, d := range docs {
		if strings.Contains(d.Path, dir) || strings.Contains(d.Text, dir) {
			t.Errorf("a file names the folder path: %+v", d)
		}
	}
}

// TestRepoDocsFollowsNoLinkAndFailsNothing checks that a symbolic link named as an instruction file is not read, so it
// cannot expose a file outside the folder, and that a work without a folder, a folder of mode none, a store error, a
// directory and an empty file give no files and no error.
func TestRepoDocsFollowsNoLinkAndFailsNothing(t *testing.T) {
	outside := t.TempDir()
	writeDoc(t, outside, "secret", "TOP-SECRET")
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "CLAUDE.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if docs := NewRepoDocs(docFolders{path: dir, mode: workbridgev1.WorkspaceRead, found: true}).RepoDocs(ctx, "w"); len(docs) != 0 {
		t.Fatalf("a link or a directory was read: %+v", docs)
	}
	plain := t.TempDir()
	writeDoc(t, plain, "AGENTS.md", "rules")
	writeDoc(t, plain, "CLAUDE.md", " \n\t")
	cases := map[string]docFolders{
		"no folder":   {found: false},
		"mode none":   {path: plain, mode: workbridgev1.WorkspaceNone, found: true},
		"store error": {path: plain, mode: workbridgev1.WorkspaceRead, found: true, err: errors.New("locked")},
	}
	for name, f := range cases {
		if docs := NewRepoDocs(f).RepoDocs(ctx, "w"); len(docs) != 0 {
			t.Errorf("%s: docs = %+v, want none", name, docs)
		}
	}
	docs := NewRepoDocs(docFolders{path: plain, mode: workbridgev1.WorkspaceRead, found: true}).RepoDocs(ctx, "w")
	if len(docs) != 1 || docs[0].Text != "rules" {
		t.Errorf("an empty file must be left out: %+v", docs)
	}
	var none *RepoDocs
	if docs := none.RepoDocs(ctx, "w"); docs != nil {
		t.Errorf("a missing reader gave %+v", docs)
	}
}
