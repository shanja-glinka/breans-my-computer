package projectkit

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// maxStackEntries bounds the names inspected across the root and all of its immediate subdirectories.
const maxStackEntries = 200

// stackOf collects what the folders of a project tell.
type stackOf struct {
	kit     *Kit // finds the programs as they are now
	stack   workbridgev1.FolderStack
	manager string // the one of JavaScript at the root
}

func (*stackOf) add(list *[]string, word string) {
	if word != "" && !slices.Contains(*list, word) {
		*list = append(*list, word)
	}
}

// InspectStack describes the project at folder without following links: what it is made of, what a run can do with it on this computer
// and which programs that lacks. An empty or unreadable folder has no description.
func (k *Kit) InspectStack(folder string) *workbridgev1.FolderStack {
	root, err := os.OpenFile(folder, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0) //nolint:gosec // the checked local folder
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	remaining := maxStackEntries
	entries, err := stackEntries(root, &remaining)
	if err != nil || len(entries) == 0 {
		return nil
	}
	// This process lives long: a tool installed since its start may lie in a folder that was not there.
	s := &stackOf{kit: &Kit{Env: withProgramDirs(k.Env)}}
	s.manager = s.look(root, entries, true, remaining > 0)
	for _, entry := range entries {
		name := entry.Name()
		if remaining == 0 || !entry.IsDir() || strings.HasPrefix(name, ".") || notAProject(name) {
			continue
		}
		s.child(root, name, &remaining)
	}
	if len(s.stack.Names) == 0 && remaining > 0 && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == "index.html" && e.Type().IsRegular() }) {
		s.stack.Names = append(s.stack.Names, "static")
	}
	slices.Sort(s.stack.Names)
	slices.Sort(s.stack.Runs)
	slices.Sort(s.stack.Missing)
	if len(s.stack.Runs)+len(s.stack.Missing) > 0 {
		if cause := k.guardCause(context.Background()); cause != "" {
			word := map[string]string{projectdeps.CauseNoBubblewrap: "bubblewrap"}[cause]
			if word == "" {
				word = "guard"
			}
			s.stack.Runs, s.stack.Missing = nil, append([]string{word}, s.stack.Missing...)
		}
	}
	return workbridgev1.NormalizeFolderStack(&s.stack)
}

// stackEntries reads a directory within the remaining budget without loading or sorting the whole directory.
func stackEntries(dir *os.File, remaining *int) ([]os.DirEntry, error) {
	entries, err := dir.ReadDir(*remaining)
	*remaining -= len(entries)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return entries, err
}

// child inspects one immediate subdirectory of the open root.
func (s *stackOf) child(root *os.File, name string, remaining *int) {
	dir, err := openStackEntry(root, name, unix.O_DIRECTORY)
	if err != nil {
		return
	}
	defer func() { _ = dir.Close() }()
	entries, err := stackEntries(dir, remaining)
	if err != nil {
		return
	}
	s.look(dir, entries, false, *remaining > 0)
	if name == "bin" && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == "rails" && e.Type().IsRegular() }) {
		s.add(&s.stack.Names, "rails")
	}
}

// look adds the technologies of one directory, the runners of its commands and the programs they lack. It returns the manager of
// JavaScript there.
func (s *stackOf) look(dir *os.File, entries []os.DirEntry, top, complete bool) (manager string) {
	v := view{read: func(name string) ([]byte, error) { return readStackFile(dir, name) }}
	var locks []string
	for _, entry := range entries {
		name := entry.Name()
		if filepath.Ext(name) == ".xcodeproj" && entry.IsDir() {
			s.add(&s.stack.Names, "swift")
		}
		if entry.Type().IsRegular() {
			v.names = append(v.names, name)
		}
		locks = append(locks, name) // the command selector uses the presence of the lock name without following it
	}
	v.has = func(name string) bool { return v.file(name) != "" }
	pkg, _ := readManifest(v.read(manifest))
	manager = stackManager(pkg, locks, s.manager, complete)
	for _, l := range languages() {
		if !l.here(v) {
			continue
		}
		for _, m := range l.marks {
			if v.file(m.file) != "" {
				s.add(&s.stack.Names, m.tech)
			}
		}
		if l.word == "" || l.topOnly && !top || l.declared && len(l.names(s.kit, v)) == 0 {
			continue
		}
		word, needs := l.word, l.needsOf(v)
		if l.word == node {
			if manager == "" {
				continue
			}
			word, needs = manager, managerNamed(manager).needs
		}
		_, missing := s.kit.starts(v, needs)
		for _, n := range missing {
			s.add(&s.stack.Missing, n.word)
		}
		if len(missing) == 0 {
			s.add(&s.stack.Runs, word)
		}
	}
	return manager
}

// needsOf are the programs a folder of the language takes: the ones of the manager its files name, or the usual ones.
func (l language) needsOf(v view) []need {
	for _, m := range l.sets {
		if v.file(m.locks...) != "" {
			return m.needs
		}
	}
	for _, m := range l.sets {
		if m.fresh == nil {
			continue
		}
		if raw, err := v.read(m.manifest); err == nil && m.fresh("\n"+string(raw)) {
			return m.needs
		}
	}
	return l.needs
}

// stackManager matches managerOf using the lock names already inspected and the parsed manifests.
func stackManager(pkg packageJSON, locks []string, inherited string, complete bool) string {
	if !complete {
		return ""
	}
	var available []string
	for _, m := range nodeManagers() {
		if slices.ContainsFunc(m.locks, func(lock string) bool { return slices.Contains(locks, lock) }) {
			available = append(available, m.name)
		}
	}
	if pkg.Scripts != nil && len(available) > 0 {
		return preferredManager(pkg, available)
	}
	if inherited != "" {
		return inherited
	}
	return npm
}

// readStackFile reads only a regular file opened relative to the already checked directory.
func readStackFile(dir *os.File, name string) ([]byte, error) {
	f, err := openStackEntry(dir, name, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxManifest {
		return nil, projectdeps.ErrNotRegular
	}
	return io.ReadAll(io.LimitReader(f, maxManifest))
}

// openStackEntry opens one direct child without following a symbolic link, including if it replaced the scanned entry.
func openStackEntry(dir *os.File, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC|flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}
