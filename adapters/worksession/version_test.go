package worksession

import (
	"strings"
	"testing"
)

// TestParseVersionAndConfigPerRelease pins which tmux releases get which
// options: an option the running tmux does not know breaks the first attach
// (the error is shown in a view mode with every key unbound). terminal-features
// exists from 3.2, get-clipboard from 3.7.
func TestParseVersionAndConfigPerRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		out                                    string
		want                                   version
		perWindowSize, sessionEnv, passthrough bool
		features, getClipboard                 bool
	}{
		{"tmux 2.8\n", version{2, 8}, false, false, false, false, false},
		{"tmux 2.9a\n", version{2, 9}, true, false, false, false, false},
		{"tmux 3.1c\n", version{3, 1}, true, false, false, false, false},
		{"tmux 3.2a\n", version{3, 2}, true, true, false, true, false},
		{"tmux 3.3a\n", version{3, 3}, true, true, true, true, false},
		{"tmux 3.6a\n", version{3, 6}, true, true, true, true, false},
		{"tmux 3.7c\n", version{3, 7}, true, true, true, true, true},
		{"tmux 3.10\n", version{3, 10}, true, true, true, true, true},
		{"tmux next-3.4\n", version{3, 4}, true, true, true, true, false},
		{"tmux master\n", version{99, 0}, true, true, true, true, true},
	} {
		got := parseVersion(tc.out)
		if got != tc.want || got.perWindowSize() != tc.perWindowSize || got.sessionEnv() != tc.sessionEnv || got.passthrough() != tc.passthrough ||
			got.terminalFeatures() != tc.features || got.getClipboard() != tc.getClipboard {
			t.Fatalf("%q = %+v window-size=%v -e=%v passthrough=%v features=%v get-clipboard=%v", tc.out, got, got.perWindowSize(), got.sessionEnv(), got.passthrough(), got.terminalFeatures(), got.getClipboard())
		}
		conf := string(got.config("/usr/bin/false"))
		if strings.Contains(conf, "allow-passthrough") != tc.passthrough || strings.Contains(conf, "window-size") {
			t.Fatalf("%q: configuration does not match the release:\n%s", tc.out, conf)
		}
		// A program's OSC 52 copy passes to the clients (Ms or the clipboard feature), a query never reads one.
		if !strings.Contains(conf, "set -s set-clipboard on\n") || !strings.Contains(conf, "set -s buffer-limit 1\n") ||
			!strings.Contains(conf, `set-hook -g pane-set-clipboard 'set-buffer " "'`) ||
			strings.Contains(conf, "terminal-features ',*:clipboard'") != tc.features ||
			strings.Contains(conf, `terminal-overrides ',*:Ms=\E]52;%p1%s;%p2%s\007'`) == tc.features ||
			strings.Contains(conf, "get-clipboard off") != tc.getClipboard {
			t.Fatalf("%q: clipboard options do not match the release:\n%s", tc.out, conf)
		}
		if !strings.Contains(conf, "default-shell /usr/bin/false") {
			t.Fatalf("%q: no default-shell in\n%s", tc.out, conf)
		}
	}
}
