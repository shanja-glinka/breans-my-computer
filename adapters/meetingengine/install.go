package meetingengine

import (
	"context"
	"net/http"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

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
		return filepath.Join(programHome, "tools", "meetings"), true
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

// Toolset holds the browser for guest meetings.
type Toolset struct {
	// Web is the headless browser that attends as a guest.
	Web webpage.Toolset
}

// Browser is the path of the headless browser, checked with its libraries against their pins.
func (t Toolset) Browser() (string, error) { return t.Web.Browser() }

// Locate returns the headless browser shared with other local tools.
func Locate(root string) (Toolset, error) {
	web, err := webpage.Locate(webpage.Beside(root))
	return Toolset{Web: web}, err
}

// Ensure installs only the browser. The worker owns speech and its packs.
func Ensure(ctx context.Context, root string, client *http.Client, progress webpage.Progress) (Toolset, error) {
	web, err := webpage.Ensure(ctx, webpage.Beside(root), client, progress)
	return Toolset{Web: web}, err
}
