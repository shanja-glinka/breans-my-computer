package webpage

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// Toolset is the installed headless browser of one version.
type Toolset struct {
	Dir    string
	Target string
}

// Browser is the path of the headless browser, checked with its libraries against their pins.
func (t Toolset) Browser() (string, error) {
	archives, _ := Pins(t.Target)
	return CheckPrograms(t.Dir, archives, browserPath, "browser/")
}

// ToolsRoot returns the directory the browser lives in: <program home>/tools/browser for the installed program, else
// ~/.breans/dev-tools/browser for a development build; installed reports which. It is "" when neither is known.
func ToolsRoot(programHome, home string) (root string, installed bool) {
	if programHome != "" {
		return filepath.Join(programHome, "tools", "browser"), true
	}
	if home == "" {
		return "", false
	}
	return filepath.Join(home, ".breans", "dev-tools", "browser"), false
}

// Beside is the directory of the browser beside the directory of another set of tools of the same program.
func Beside(tools string) string { return filepath.Join(filepath.Dir(tools), "browser") }

// Locate returns the installed browser of [ChromeVersion] under root, or [ErrNotInstalled].
func Locate(root string) (Toolset, error) {
	target := Target()
	if _, ok := Pins(target); !ok {
		return Toolset{}, fmt.Errorf("%w: no browser for %s", ErrNotInstalled, target)
	}
	dir := filepath.Join(root, ChromeVersion)
	if _, err := os.Stat(filepath.Join(dir, InstalledFile)); err != nil {
		return Toolset{}, fmt.Errorf("%w: browser %s", ErrNotInstalled, ChromeVersion)
	}
	return Toolset{Dir: dir, Target: target}, nil
}

// Ensure installs the browser of [ChromeVersion] under root when it is missing.
func Ensure(ctx context.Context, root string, client *http.Client, progress Progress) (Toolset, error) {
	if t, err := Locate(root); err == nil {
		return t, nil
	}
	target := Target()
	archives, ok := Pins(target)
	if !ok {
		return Toolset{}, fmt.Errorf("%w: no browser for %s", ErrNotInstalled, target)
	}
	dir, err := Install(ctx, Set{root, ChromeVersion, "Браузер", target, archives}, client, progress)
	if err != nil {
		return Toolset{}, err
	}
	return Toolset{Dir: dir, Target: target}, nil
}

// downloaded is how much of the browser an unfinished installation under root has brought, and how much there is.
func downloaded(root string) (have, all int64) {
	archives, _ := Pins(Target())
	for _, a := range archives {
		all += a.Size
		if st, err := os.Lstat(filepath.Join(root, partPrefix+a.SHA256)); err == nil {
			have += st.Size()
		}
	}
	return have, all
}
