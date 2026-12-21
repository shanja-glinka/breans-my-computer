package desktoptool

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"time"
)

// openURL hands one checked link to the default handler of the operating system: open on macOS, xdg-open on Linux and the URL
// handler of Windows. The link is a single argument, never a shell word.
func openURL(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "/usr/bin/open", url) //nolint:gosec // one checked https://, tg:// or privacy-pane link as a single argument, no shell
	case "linux":
		cmd = exec.CommandContext(ctx, "xdg-open", url) //nolint:gosec // see above
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", url) //nolint:gosec // see above
	default:
		return errors.New("desktop_url_unsupported")
	}
	return cmd.Run()
}
