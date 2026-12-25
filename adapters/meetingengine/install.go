package meetingengine

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// The installer, the checks of the pins and the headless browser belong to package webpage (D-223), the speech programs and the
// models to package speechengine (D-225); the sign-in browser is a set of this package.

// ErrNotInstalled reports that a program of the meetings is not (yet) on the computer.
var ErrNotInstalled = webpage.ErrNotInstalled

// ErrTampered reports that an installed program differs from its pin: it is never run.
var ErrTampered = webpage.ErrTampered

// HostError reports that this computer cannot run the programs of the meetings.
type HostError = webpage.HostError

// ToolsRoot returns the directory the toolsets live in: <program home>/tools/meetings for the installed program, else
// ~/.breans/dev-tools/meetings for a development build; installed reports which. It is "" when neither is known. The browser lies in
// the directory [webpage.Beside] it.
func ToolsRoot(programHome, home string) (root string, installed bool) {
	if programHome != "" {
		return speechengine.ToolsRoot(programHome), true
	}
	if home == "" {
		return "", false
	}
	return filepath.Join(home, ".breans", "dev-tools", "meetings"), false
}

// Installing reports that an installation of the meeting programs or of the browser runs now.
func Installing(root string) bool {
	return webpage.Installing(root) || webpage.Installing(webpage.Beside(root))
}

// Toolset is the installed speech programs and models with the headless browser.
type Toolset struct {
	speechengine.Toolset
	// Web is the headless browser that attends as a guest.
	Web webpage.Toolset
}

// Browser is the path of the headless browser, checked with its libraries against their pins.
func (t Toolset) Browser() (string, error) { return t.Web.Browser() }

// Locate returns the installed speech toolset under root with the browser beside it, or [ErrNotInstalled].
func Locate(root string) (Toolset, error) {
	speech, err := speechengine.Locate(root)
	if err != nil {
		return Toolset{}, err
	}
	web, err := webpage.Locate(webpage.Beside(root))
	if err != nil {
		return Toolset{}, err
	}
	return Toolset{Toolset: speech, Web: web}, nil
}

// Ensure installs the speech toolset under root and the browser beside it when they are missing. One installation runs at a time; a
// second caller waits for it.
func Ensure(ctx context.Context, root string, client *http.Client, progress webpage.Progress) (Toolset, error) {
	if t, err := Locate(root); err == nil {
		return t, nil
	}
	if _, ok := speechengine.Pins(webpage.Target()); !ok {
		return Toolset{}, fmt.Errorf("%w: no meeting tools for %s", ErrNotInstalled, webpage.Target())
	}
	if _, err := webpage.Ensure(ctx, webpage.Beside(root), client, progress); err != nil {
		return Toolset{}, err
	}
	if _, err := speechengine.Ensure(ctx, root, client, progress); err != nil {
		return Toolset{}, err
	}
	return Locate(root)
}
