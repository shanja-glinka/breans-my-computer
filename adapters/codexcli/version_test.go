package codexcli_test

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport/clisupporttest"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

type cliVersionRunner struct{ version string }

func (cliVersionRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r cliVersionRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte("codex-cli " + r.version + "\n"), nil
}

func TestBothHostsRunTheRangeAndReportOnlyCheckedVersionsAsVerified(t *testing.T) {
	t.Parallel()
	minimum := clisupport.Minimum(clisupport.Codex)
	below, major := clisupporttest.Below(minimum), clisupporttest.NextMajor(minimum)
	newer := clisupporttest.NextPatch(codexcli.PinnedVersion)
	later := clisupporttest.NextMinor(codexcli.PinnedVersion)
	for _, tc := range []struct {
		version            string
		ownLogin, isolated bool
		blocked            string
	}{
		{later, true, false, ""},
		{minimum, false, true, ""},
		{below, true, false, "обновите codex до ≥ " + minimum},
		{"0.167.0", false, true, "unverified codex version 0.167.0"},
		// D-172 item 1: the shared host runs a newer version of the range too; the probe still reports the checked one.
		{newer, false, true, ""},
		{later, false, true, ""},
		{major, false, true, "unverified codex version " + major},
		// A prerelease or build suffix is not the stable version of its prefix: the whole token is the version.
		{newer + "-alpha.1", false, true, "unverified codex version " + newer + "-alpha.1"},
		{newer + "+build.5", false, true, "unverified codex version " + newer + "+build.5"},
		{newer + "-rc.1", true, false, "codex " + newer + "-rc.1 не поддерживается"},
		{codexcli.PinnedVersion, false, true, ""},
	} {
		caps, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: cliVersionRunner{tc.version}, OwnLogin: tc.ownLogin, Isolated: tc.isolated}).Probe(t.Context())
		if err != nil || caps.CLIVersion != tc.version || caps.VerifiedVersion != codexcli.PinnedVersion || (tc.blocked == "") != (caps.Blocked == "") || !strings.HasPrefix(caps.Blocked, tc.blocked) {
			t.Errorf("%s own=%v: blocked %q verified %q %v", tc.version, tc.ownLogin, caps.Blocked, caps.VerifiedVersion, err)
		}
	}
}
