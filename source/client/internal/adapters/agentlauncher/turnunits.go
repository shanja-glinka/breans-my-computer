package agentlauncher

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// turnUnitPattern is the name of the unit the root launcher runs a model turn in.
var turnUnitPattern = regexp.MustCompile(`^threads-turn-[0-9A-Za-z_-]+\.service$`)

// systemctlPath is the system manager's client on every supported host (Debian, Ubuntu).
const systemctlPath = "/bin/systemctl"

// turnUnitListTimeout bounds one listing; a poll never waits longer for its report.
const turnUnitListTimeout = 5 * time.Second

// maxTurnUnits bounds the names of one listing: a host that runs more turn units reports none, since a report that cannot name every
// unit proves nothing (IMPL-084 phase 4-O6).
const maxTurnUnits = 256

// TurnUnitsNow is [Launcher.LiveTurnUnits] for a poll: bounded by its own timeout, and ok false
// when the listing failed, so the poll then reports nothing rather than a false zero.
func (l *Launcher) TurnUnitsNow() (units []string, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), turnUnitListTimeout)
	defer cancel()
	names, err := l.LiveTurnUnits(ctx)
	return names, err == nil
}

// LiveTurnUnits lists the turn units that systemd still runs: active, activating, deactivating or reloading (IMPL-060). Their names
// have no .service suffix: threads-turn-<turn> (IMPL-084 phase 4-O6). An empty list is the host's evidence that no model turn of any earlier
// attempt has a process left, whatever its journal knew; the Orchestrator then closes the attempts it holds in outcome_unknown for this
// host. A failed listing, or one with more than maxTurnUnits names, is an error, never an empty list. The listing needs no privilege.
func (l *Launcher) LiveTurnUnits(ctx context.Context) ([]string, error) {
	out, err := exec.CommandContext(ctx, systemctlPath, "list-units", "--plain", "--no-legend", "--full",
		"--state=active,activating,deactivating,reloading", "threads-turn-*").Output()
	if err != nil {
		return nil, fmt.Errorf("list turn units: %w", err)
	}
	names := turnUnitNames(out)
	if len(names) > maxTurnUnits {
		return nil, fmt.Errorf("list turn units: %d units, more than %d", len(names), maxTurnUnits)
	}
	return names, nil
}

// turnUnitNames returns the turn units named at the start of the lines of a plain unit listing, without their .service suffix. The list
// is never nil.
func turnUnitNames(listing []byte) []string {
	names := []string{}
	scanner := bufio.NewScanner(bytes.NewReader(listing))
	for scanner.Scan() {
		fields := bytes.Fields(scanner.Bytes())
		if len(fields) > 0 && turnUnitPattern.Match(fields[0]) {
			names = append(names, strings.TrimSuffix(string(fields[0]), ".service"))
		}
	}
	return names
}
