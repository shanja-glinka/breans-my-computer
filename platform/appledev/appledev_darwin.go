// Package appledev finds the developer tools of Apple on this computer.
package appledev

import (
	"os"
	"path/filepath"
)

// CommandLineTools is where the tools live without Xcode.
const CommandLineTools = "/Library/Developer/CommandLineTools"

// Find returns the folder of the developer tools, its libraries and its programs, or empty values when there is none. The programs are
// called there and not in /usr/bin, whose ones write to a cache of the person and stop at an unread licence.
func Find() (dir, sdk string, bins []string) {
	if hasGit(CommandLineTools) {
		return CommandLineTools, CommandLineTools + "/SDKs/MacOSX.sdk", []string{CommandLineTools + "/usr/bin"}
	}
	xcode, err := filepath.EvalSymlinks("/private/var/db/xcode_select_link")
	if err != nil {
		xcode = "/Applications/Xcode.app/Contents/Developer"
	}
	if !hasGit(xcode) {
		return "", "", nil
	}
	return xcode, xcode + "/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk",
		[]string{xcode + "/usr/bin", xcode + "/Toolchains/XcodeDefault.xctoolchain/usr/bin"}
}

func hasGit(dir string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	_, err = root.Stat("usr/bin/git")
	return err == nil
}
