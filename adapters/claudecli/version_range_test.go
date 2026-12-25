package claudecli_test

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport/clisupporttest"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

type claudeVersionRunner struct{ version string }

func (claudeVersionRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r claudeVersionRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte(r.version + " (Claude Code)\n"), nil
}

// TestBothHostsRunTheRangeAndReportOnlyCheckedVersionsAsVerified pins D-172 item 1: the platform host and the owner's
// computer run every version of the range, the probe still reports the checked version as the verified one, and a
// version outside the range blocks the route.
func TestBothHostsRunTheRangeAndReportOnlyCheckedVersionsAsVerified(t *testing.T) {
	t.Parallel()
	minimum := clisupport.Minimum(clisupport.Claude)
	below, newer := clisupporttest.Below(minimum), clisupporttest.NextPatch(claudecli.PinnedVersion)
	major := clisupporttest.NextMajor(minimum)
	for _, tc := range []struct {
		version  string
		ownLogin bool
		blocked  string
	}{
		{claudecli.PinnedVersion, false, ""},
		{minimum, false, ""},
		{newer, false, ""},
		{clisupporttest.NextMinor(newer), true, ""},
		{below, false, "unverified claude version " + below},
		{below, true, "обновите claude до ≥ " + minimum},
		{major, false, "unverified claude version " + major},
		// A prerelease or build suffix is no stable version and is not read as its numeric prefix: the whole token is refused.
		{newer + "-beta.1", false, "unverified claude version " + newer + "-beta.1"},
		{newer + "+build.5", true, "claude " + newer + "+build.5 не поддерживается"},
	} {
		caps, err := claudecli.New(claudecli.Config{Bin: "claude", Runner: claudeVersionRunner{tc.version}, OwnLogin: tc.ownLogin}).Probe(t.Context())
		if err != nil || (tc.blocked == "") != (caps.Blocked == "") || !strings.HasPrefix(caps.Blocked, tc.blocked) {
			t.Errorf("%s own=%v: blocked %q verified %q %v", tc.version, tc.ownLogin, caps.Blocked, caps.VerifiedVersion, err)
		}
		if caps.CLIVersion != tc.version {
			t.Errorf("%s: read as %q", tc.version, caps.CLIVersion)
		}
		if tc.blocked == "" && caps.VerifiedVersion != claudecli.PinnedVersion {
			t.Errorf("%s: verified %q, want the checked %s", tc.version, caps.VerifiedVersion, claudecli.PinnedVersion)
		}
	}
}
