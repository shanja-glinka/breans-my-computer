package personalupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// cleanupCLI removes the program's own copies of the provider CLIs that no kept release names (IMPL-115): every update of a CLI adds
// 300-400 MB. A copy too many costs space and a copy too few costs a turn, so any doubt keeps them all: a live work session, a list of
// processes that cannot be read, or a kept release whose list is missing or damaged. A copy also stays while something in use names it,
// when the program did not install it itself, and until the copy of the current release stands. What is not removed now is met again at
// the next start of the program.
func cleanupCLI(ctx context.Context, l Layout, refs References, inUse func(context.Context) ([]string, error)) {
	if refs == nil || inUse == nil {
		return
	}
	if live, known, err := refs(ctx); err != nil || !known || len(live) != 0 {
		return
	}
	lock, free, err := l.State().TryLock("cli.lock")
	if err != nil || !free {
		return
	}
	defer func() { _ = lock.Release() }()
	named, current, ok := namedCLIs(l)
	if !ok {
		return
	}
	used, err := inUse(ctx)
	if err != nil || len(used) == 0 {
		return
	}
	for _, executor := range []string{clisupport.Claude, clisupport.Codex} {
		parent := filepath.Join(l.Home, "cli", executor)
		if !installedCopy(l, filepath.Join(parent, current[executor])) {
			continue
		}
		// The directory is pinned: the names below are met inside it and no link leads out of it.
		root, err := os.OpenRoot(parent)
		if err != nil {
			continue
		}
		copies, _ := os.ReadDir(parent)
		for _, c := range copies {
			dir := filepath.Join(parent, c.Name())
			if !c.IsDir() || !stableCopy(c.Name()) || named[executor][c.Name()] || !installedCopy(l, dir) ||
				slices.ContainsFunc(used, func(text string) bool { return strings.Contains(text, dir+string(filepath.Separator)) }) {
				continue
			}
			_ = root.RemoveAll(c.Name())
		}
		_ = root.Close()
	}
}

// installedCopy reports whether dir is a copy this program installed: a real directory inside the program's own whose receipt names the
// version of the directory.
func installedCopy(l Layout, dir string) bool {
	receipt := filepath.Join(dir, "receipt.json")
	if l.checkReal(receipt) != nil {
		return false
	}
	raw, err := readRegularCapped(receipt, maxCLIReceiptBytes)
	if err != nil {
		return false
	}
	var r cliReceipt
	version := filepath.Base(dir)
	return json.Unmarshal(raw, &r) == nil && (r.Target.Version == version || strings.HasPrefix(r.Target.Version, version+"-"))
}

// namedCLIs returns the versions the lists of the kept releases name by executor and those of the current release; ok is false when any
// of the lists is missing or damaged, so nothing is known.
func namedCLIs(l Layout) (named map[string]map[string]bool, current map[string]string, ok bool) {
	cur, err := linkTarget(l.Current())
	if err != nil || l.checkReal(l.Versions()) != nil {
		return nil, nil, false
	}
	versions, err := os.ReadDir(l.Versions())
	if err != nil {
		return nil, nil, false
	}
	named = map[string]map[string]bool{clisupport.Claude: {}, clisupport.Codex: {}}
	for _, v := range versions {
		// What is no release directory, a .DS_Store among them, names no copy; an unfinished release has no whole list yet and stops here.
		if _, _, release := parseVersionName(strings.TrimSuffix(v.Name(), ".partial")); !release {
			continue
		}
		list, err := cliVersionsOf(l, filepath.Join(l.Versions(), v.Name(), "cli.json"))
		if err != nil {
			return nil, nil, false
		}
		for executor, version := range list {
			named[executor][version] = true
		}
		if v.Name() == cur {
			current = list
		}
	}
	return named, current, current != nil
}

// stableCopy reports whether name is the directory of an installed copy: a plain X.Y.Z version.
func stableCopy(name string) bool {
	parts := strings.Split(name, ".")
	return len(parts) == 3 && !slices.ContainsFunc(parts, func(p string) bool {
		_, err := strconv.ParseUint(p, 10, 32)
		return err != nil
	})
}

// cliVersionsOf reads the version of both executors from the CLI list of a release. The list of an older release may name a version below
// the range of this program, so only the versions are read.
func cliVersionsOf(l Layout, path string) (map[string]string, error) {
	if err := l.checkReal(path); err != nil {
		return nil, err
	}
	raw, err := readRegularCapped(path, MaxCLIManifestBytes)
	if err != nil {
		return nil, err
	}
	var list struct {
		CLI map[string]struct {
			Version string `json:"version"`
		} `json:"cli"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, executor := range []string{clisupport.Claude, clisupport.Codex} {
		version := list.CLI[executor].Version
		if !stableCopy(version) {
			return nil, ErrDamaged
		}
		out[executor] = version
	}
	return out, nil
}
