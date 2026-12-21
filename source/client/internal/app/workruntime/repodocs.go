package workruntime

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// repoDocNames returns the instruction files of a repository the work core reads at the root of the work folder, in the
// order they are shown (IMPL-070, D-127): the file Codex and other agents read, then the file of Claude Code.
func repoDocNames() []string { return []string{"AGENTS.md", "CLAUDE.md"} }

// maxRepoDocRead bounds what is read of one instruction file. The core shows less of it (its cap of a file in the data
// layer); the rest of a longer file is reported by its size and never read.
const maxRepoDocRead = 8 << 10

// RepoDocs reads the instruction files of the repository in the work folder of a work (IMPL-070, D-127), so the
// participants of the work, the cooperator included, whose turn has no folder, are shown the rules of the repository they
// work in. The folder path stays on the computer: a file is named by its name inside the folder. Its text does leave the
// computer, as every text of a work does: it is part of the data layer of an attempt, which goes to Core with the attempt.
type RepoDocs struct {
	folders folderReader
}

// folderReader is the one method of FolderStore the reader needs.
type folderReader interface {
	// Folder returns the stored path and mode of the work and whether a row exists.
	Folder(ctx context.Context, workID string) (path, mode string, found bool, err error)
}

// NewRepoDocs wires the reader to the store of the work folders.
func NewRepoDocs(folders folderReader) *RepoDocs { return &RepoDocs{folders: folders} }

// RepoDocs returns the instruction files of the work folder of workID. A work without a folder has none. A file is read
// only when it is a regular file directly in the folder: a symbolic link is never followed, so a link named AGENTS.md
// cannot make the work core read a file outside the folder. A missing, unreadable or empty file is left out; nothing here
// fails a schedule, because the rules of a repository are a help to the work and never a condition of running it.
func (r *RepoDocs) RepoDocs(ctx context.Context, workID string) []work.RepoDoc {
	if r == nil || r.folders == nil {
		return nil
	}
	path, mode, found, err := r.folders.Folder(ctx, workID)
	if err != nil || !found || path == "" || mode == workbridgev1.WorkspaceNone {
		return nil
	}
	var out []work.RepoDoc
	for _, name := range repoDocNames() {
		if doc, ok := readRepoDoc(filepath.Join(path, name), name); ok {
			out = append(out, doc)
		}
	}
	return out
}

// readRepoDoc reads the start of one instruction file. The text is valid UTF-8: a rune cut by the bound and any other
// invalid byte is dropped, so the size of the file, not the length of the text, tells whether all of it was read.
func readRepoDoc(full, name string) (work.RepoDoc, bool) {
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() {
		return work.RepoDoc{}, false
	}
	f, err := os.Open(full) //nolint:gosec // the name is one of repoDocNames() inside the checked work folder
	if err != nil {
		return work.RepoDoc{}, false
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		// The file was replaced between the check and the open, by a link for one: it is not read.
		return work.RepoDoc{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRepoDocRead))
	if err != nil {
		return work.RepoDoc{}, false
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(raw), ""))
	if text == "" {
		return work.RepoDoc{}, false
	}
	size := info.Size()
	if size <= int64(len(raw)) {
		// The whole file was read; trimming and dropped bytes are not a part left unread.
		size = int64(len(text))
	}
	return work.RepoDoc{Path: name, Text: text, Size: size}, true
}
