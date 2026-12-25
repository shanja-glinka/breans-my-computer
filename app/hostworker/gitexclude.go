package hostworker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
)

// serviceExcludes returns the patterns of the files the host and the work core keep in a work folder: the directory of the notes of
// the works (.breans) and the files of the session of a task, of the CLI settings and of the resources (.breans-*). They belong
// to the platform and never to the project of the owner (live check of IMPL-072 on 17 November, defect 3).
func serviceExcludes() []string { return []string{".breans/", ".breans-*"} }

// maxExcludeBytes bounds the local exclude file the host reads before it adds its lines; a larger one is left as it is.
const maxExcludeBytes = 256 << 10

// excludeServiceFiles adds serviceExcludes to the local exclude file of the repository whose working tree is folder, <folder>/.git/info/exclude:
// a file of the clone that is never versioned, so the .gitignore of the owner's project is not touched. A line that is there already is not
// written again.
//
// The folder is written by the agents of the work, so the host follows no path and no pointer of theirs (review of the live fixes of
// IMPL-072, P1): it opens the folder once and reaches .git, info and exclude by names relative to the directories it holds open (os.Root),
// so a link or a renamed directory put in place of the folder, of .git or of info after a check leads nowhere outside the folder. Only the
// folder's own .git directory is written. A worktree (a .git file) is left alone: its common directory is named by a file the agents can
// write, and the host does not know it from its own records; the rule of the prompt and the .gitignore of the notes keep the service files
// out of its commits. Whenever a check fails the folder is left alone with no error, and the turn goes on.
func excludeServiceFiles(folder string) error { return excludeServiceFilesStep(folder, nil) }

// excludeServiceFilesStep is excludeServiceFiles with between, when it is not nil, called after each step by its name ("folder", "git",
// "info"): a test changes the folder there, as an agent could between two steps of the host.
func excludeServiceFilesStep(folder string, between func(step string)) error {
	step := func(name string) {
		if between != nil {
			between(name)
		}
	}
	top, err := os.OpenRoot(folder)
	if err != nil {
		return nil //nolint:nilerr // a folder that cannot be opened is left alone: the turn checks it on its own
	}
	defer top.Close() //nolint:errcheck // a directory opened to write one file
	step("folder")
	git, ok := openSubdir(top, ".git")
	if !ok {
		return nil
	}
	defer git.Close() //nolint:errcheck // a directory opened to write one file
	step("git")
	switch fi, err := git.Lstat("info"); {
	case errors.Is(err, os.ErrNotExist):
		if err := git.Mkdir("info", 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("make the info directory of git: %w", err)
		}
	case err != nil:
		return err
	case !fi.IsDir():
		return nil // a link or a file in place of the info directory
	}
	info, ok := openSubdir(git, "info")
	if !ok {
		return nil
	}
	defer info.Close() //nolint:errcheck // a directory opened to write one file
	step("info")
	if have, err := info.Lstat("exclude"); err == nil && !have.Mode().IsRegular() {
		return nil
	}
	// The file is opened without following a link and without waiting (a FIFO put in its place cannot hold the turn), and its kind
	// and size are read from the open file, so what was checked is what is read and written.
	f, err := info.OpenFile("exclude", os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o644)
	if err != nil {
		return nil //nolint:nilerr // an exclude file the host cannot open as a plain file is left alone
	}
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > maxExcludeBytes {
		return errors.Join(err, f.Close())
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxExcludeBytes+1))
	if err != nil || len(raw) > maxExcludeBytes {
		return errors.Join(err, f.Close())
	}
	_, werr := f.WriteString(missingExcludes(string(raw)))
	return errors.Join(werr, f.Close())
}

// openSubdir opens the directory name inside parent, a directory the host holds open, and reports false unless name is a directory
// itself, not a link, and the directory opened is the one checked. os.Root keeps every later step inside it.
func openSubdir(parent *os.Root, name string) (*os.Root, bool) {
	checked, err := parent.Lstat(name)
	if err != nil || !checked.IsDir() {
		return nil, false
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, false
	}
	opened, err := sub.Stat(".")
	if err != nil || !os.SameFile(opened, checked) {
		sub.Close() //nolint:errcheck,gosec // not used
		return nil, false
	}
	return sub, true
}

// missingExcludes returns what is to be appended to an exclude file that holds have: the lines of serviceExcludes it lacks, after a
// line break when have does not end with one; empty when it holds them all.
func missingExcludes(have string) string {
	lines := strings.Split(strings.ReplaceAll(have, "\r\n", "\n"), "\n")
	var add strings.Builder
	for _, line := range serviceExcludes() {
		if !slices.Contains(lines, line) {
			add.WriteString(line + "\n")
		}
	}
	if add.Len() > 0 && have != "" && !strings.HasSuffix(have, "\n") {
		// The file does not end with a line break: the first line of the host starts a line of its own.
		return "\n" + add.String()
	}
	return add.String()
}
