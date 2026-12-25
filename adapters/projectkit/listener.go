package projectkit

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// serves reports whether the address is of the started server and not of a neighbour that listens on this computer already: everyone
// who listens on the port is of the group of the server. Where the system has no lsof the address is believed.
func (k *Kit) serves(ctx context.Context, server *process, address *url.URL) bool {
	program := ""
	for _, at := range []string{"/usr/sbin/lsof", "/usr/bin/lsof"} {
		if _, err := os.Stat(at); err == nil {
			program = at
			break
		}
	}
	if program == "" {
		return true
	}
	list, _ := k.output(ctx, os.TempDir(), program, "-nP", "-iTCP:"+portOf(address), "-sTCP:LISTEN", "-Fg")
	return ofGroup(list, server.guard.Process.Pid)
}

// ofGroup reads what lsof printed, a line g<number> for the group of every listener.
func ofGroup(list string, group int) bool {
	found := false
	for line := range strings.Lines(list) {
		if number, ok := strings.CutPrefix(strings.TrimSpace(line), "g"); ok {
			if number != strconv.Itoa(group) {
				return false
			}
			found = true
		}
	}
	return found
}
