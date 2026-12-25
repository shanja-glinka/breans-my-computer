package speechengine

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// Toolset is an installed set of the speech programs and models of one version. The installer and the checks of the pins belong to
// package webpage (D-223).
type Toolset struct {
	Dir    string
	Target string
}

// ToolsRoot returns the directory of the speech toolsets in the home of the installed program. The meetings had it first: the models
// are not downloaded a second time.
func ToolsRoot(programHome string) string { return filepath.Join(programHome, "tools", "meetings") }

// Path is the absolute path of a file of the toolset.
func (t Toolset) Path(rel string) string { return filepath.Join(t.Dir, filepath.FromSlash(rel)) }

// Recognizer is the path of the recognition program, checked with its runtime library and the models it loads (weights,
// tokens, voice activity) against their pins.
func (t Toolset) Recognizer() (string, error) {
	archives, _ := Pins(t.Target)
	return webpage.CheckPrograms(t.Dir, archives, asrPath, "lib/", "models/")
}

// Check runs the recognition program for a moment. A computer that cannot run it answers a *[webpage.HostError].
func (t Toolset) Check(ctx context.Context) error {
	program, err := t.Recognizer()
	if err != nil {
		return err
	}
	if err := webpage.CheckLibraries(ctx, program); err != nil {
		return err
	}
	run, done := context.WithTimeout(ctx, webpage.CheckTimeout)
	defer done()
	var out bytes.Buffer
	cmd := webpage.GroupCommand(run, program, []string{"PATH=/usr/bin:/bin"}, "--help") // its usage is printed once its libraries are loaded
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if bytes.Contains(out.Bytes(), []byte("--silero-vad-model")) {
		return nil
	}
	return webpage.HostFailure("the recognition program", out.String(), err)
}

// Locate returns the installed toolset of [ToolsetVersion] under root, or [webpage.ErrNotInstalled].
func Locate(root string) (Toolset, error) {
	target := webpage.Target()
	if _, ok := Pins(target); !ok {
		return Toolset{}, fmt.Errorf("%w: no speech tools for %s", webpage.ErrNotInstalled, target)
	}
	dir := filepath.Join(root, ToolsetVersion)
	if _, err := os.Stat(filepath.Join(dir, webpage.InstalledFile)); err != nil {
		return Toolset{}, fmt.Errorf("%w: %s", webpage.ErrNotInstalled, ToolsetVersion)
	}
	return Toolset{Dir: dir, Target: target}, nil
}

// Ensure installs the toolset of [ToolsetVersion] under root when it is missing. One installation runs at a time; a second caller
// waits for it.
func Ensure(ctx context.Context, root string, client *http.Client, progress webpage.Progress) (Toolset, error) {
	if t, err := Locate(root); err == nil {
		return t, nil
	}
	target := webpage.Target()
	archives, ok := Pins(target)
	if !ok {
		return Toolset{}, fmt.Errorf("%w: no speech tools for %s", webpage.ErrNotInstalled, target)
	}
	set := webpage.Set{Root: root, Version: ToolsetVersion, Title: "Распознавание речи", Target: target, Archives: archives}
	if _, err := webpage.Install(ctx, set, client, progress); err != nil {
		return Toolset{}, err
	}
	return Locate(root)
}
