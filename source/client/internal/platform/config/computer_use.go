package config

import (
	"os"
	"path/filepath"
)

// codexComputerUseClient is where the Codex app installs its Computer Use client in the user's home on macOS.
const codexComputerUseClient = ".codex/computer-use/Codex Computer Use.app/Contents/SharedSupport/SkyComputerUseClient.app/Contents/MacOS/SkyComputerUseClient"

// CodexComputerUseCommand returns the Codex Computer Use client of the current user when it is installed as an executable file, and
// an empty string otherwise. The owner installs it with the Codex app and grants it access to each app it may operate.
func CodexComputerUseCommand() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return CodexComputerUseCommandAt(home)
}

// CodexComputerUseCommandAt resolves the native client in the system account's home, even when the CLI runs with a private HOME.
func CodexComputerUseCommandAt(home string) string {
	if !filepath.IsAbs(home) {
		return ""
	}
	path := filepath.Join(home, codexComputerUseClient)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return path
}
