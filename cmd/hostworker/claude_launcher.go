package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// pinClaudeLauncher executes the checked bytes from a private directory. For profile
// scripts it keeps the selected basename in $0 and pins their exec claude lookup.
func pinClaudeLauncher(p *ports.Process) (func(), error) {
	bin, cli := p.Executable, p.WorkspaceCLI
	if bin.LauncherTarget == "" && cli.Path == "" {
		return nil, nil
	}
	if p.Argv[0] != bin.Path {
		return nil, errors.New("the resolved Claude command changed before start")
	}
	// Use the system temp root on the supported Unix hosts. TMPDIR may be
	// relative to the parent cwd or contain a PATH-list separator.
	dir, err := os.MkdirTemp("/tmp", "breans-claude-launcher-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	command := filepath.Join(dir, filepath.Base(bin.Path))
	switch {
	case bin.LauncherTarget != "":
		err = snapshotLauncher(bin, command)
	case bin != cli:
		err = errors.New("the directly invoked CLI differs from the workspace probe")
	default:
		command, err = snapshotCLI(cli, dir)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	if bin.LauncherTarget != "" && cli.Path != "" {
		if err := snapshotExecutable(cli.Path, filepath.Join(dir, clisupport.Claude), cli.Digest); err != nil {
			cleanup()
			return nil, err
		}
		// The launcher consumes the first claude on PATH. The parent of any
		// remaining relative PATH entry now has no bearing on that choice.
		env := processenv.Normalize(p.Env)
		path := dir
		for _, kv := range env {
			if value, ok := strings.CutPrefix(kv, "PATH="); ok {
				path = dir + string(os.PathListSeparator) + value
				break
			}
		}
		p.Env = processenv.Normalize(append(env, "PATH="+path))
	}
	p.Argv = slices.Clone(p.Argv)
	p.Argv[0] = command
	return cleanup, nil
}

func snapshotLauncher(bin ports.Binary, command string) error {
	if target, err := filepath.EvalSymlinks(bin.Path); err != nil || target != bin.LauncherTarget || !clisupport.IsClaudeWorkExecutable(target) {
		return errors.New("the claude-work profile launcher changed before start")
	}
	if err := snapshotExecutable(bin.LauncherTarget, command, bin.Digest); err != nil {
		return err
	}
	if current, err := filepath.EvalSymlinks(bin.Path); err != nil || current != bin.LauncherTarget {
		return errors.New("the claude-work profile launcher changed before start")
	}
	return nil
}

// codexPackageFile marks the root of a native Codex package: bin/codex starts bin/codex-code-mode-host and finds codex-path/rg beside itself.
const codexPackageFile = "codex-package.json"

// snapshotCLI copies the checked CLI into dir and returns the path of the copy. The copy of a native Codex package keeps the layout of
// the package: every other file is a link to the installed one, since the CLI looks for its own parts next to its executable.
func snapshotCLI(cli ports.Binary, dir string) (string, error) {
	name, bin := filepath.Base(cli.Path), filepath.Dir(cli.Path)
	root := filepath.Dir(bin)
	if _, err := os.Stat(filepath.Join(root, codexPackageFile)); err != nil || filepath.Base(bin) != "bin" {
		command := filepath.Join(dir, name)
		return command, snapshotExecutable(cli.Path, command, cli.Digest)
	}
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		return "", err
	}
	if err := linkEntries(root, dir, "bin"); err != nil {
		return "", err
	}
	if err := linkEntries(bin, filepath.Join(dir, "bin"), name); err != nil {
		return "", err
	}
	command := filepath.Join(dir, "bin", name)
	return command, snapshotExecutable(cli.Path, command, cli.Digest)
}

// linkEntries links every entry of from in to, except the named one.
func linkEntries(from, to, except string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == except {
			continue
		}
		if err := os.Symlink(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func snapshotExecutable(path, destination, digest string) error {
	if !filepath.IsAbs(path) {
		return errors.New("the Claude executable path is not absolute")
	}
	source, err := os.Open(path) //nolint:gosec // the resolved executable, checked against its digest
	if err != nil {
		return err
	}
	defer source.Close() //nolint:errcheck // read-only source
	info, err := source.Stat()
	if err != nil {
		return err
	}
	visible, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || !os.SameFile(info, visible) {
		return errors.New("the checked Claude executable was replaced")
	}
	snapshot, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700) //nolint:gosec // private temp directory
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(snapshot, h), source)
	if err := errors.Join(copyErr, snapshot.Close()); err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest {
		return errors.New("the checked Claude executable contents changed")
	}
	return nil
}

// launcherSession keeps the private script until the child is reaped.
type launcherSession struct {
	*processhost.Session // the whole session: a protected input needs its write deadline (IMPL-116)
	cleanup              func()
}

var _ ports.SessionDeadlineWriter = (*launcherSession)(nil)

func (s *launcherSession) Wait() error {
	defer s.cleanup()
	return s.Session.Wait()
}
