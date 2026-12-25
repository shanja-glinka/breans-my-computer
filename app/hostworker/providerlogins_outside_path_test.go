package hostworker

import (
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// IMPL-087 r3 D03: the report says, for each command login, only whether its program lies in the folder the computer scans outside the
// PATH of its program; a command of the same name elsewhere, the primary login and a computer whose PATH has the folder say nothing.
func TestTheReportFlagsACommandOutsideThePath(t *testing.T) {
	local := filepath.Join(t.TempDir(), ".local", "bin")
	for name, tc := range map[string]struct {
		outside string
		want    map[string]bool
	}{
		"the PATH lacks the folder": {local, map[string]bool{"codex-work": true, "codex-work-2": false, "codex": false}},
		"the PATH has the folder":   {"", map[string]bool{"codex-work": false, "codex-work-2": false, "codex": false}},
	} {
		reg, err := OpenLoginRegistry(LoginRegistryConfig{Root: t.TempDir(), Executors: []string{"codex"}, OutsidePath: tc.outside, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Update(func(r *providerlogins.Registry) error {
			r.Logins = append(r.Logins,
				providerlogins.Login{ID: liveLoginB, Executor: "codex", Kind: providerlogins.KindCommand, Label: "codex-work", Generation: 1, Enabled: true, Binding: providerlogins.Binding{InvokedPath: filepath.Join(local, "codex-work")}},
				providerlogins.Login{ID: liveLoginC, Executor: "codex", Kind: providerlogins.KindCommand, Label: "codex-work-2", Generation: 1, Enabled: true, Binding: providerlogins.Binding{InvokedPath: "/home/owner/bin/codex-work-2"}})
			r.Revision++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		report := reg.Report()
		if len(report) != 1 || len(report[0].Items) != 3 {
			t.Fatalf("%s: report %+v", name, report)
		}
		for _, item := range report[0].Items {
			if item.OutsidePath != tc.want[item.Label] {
				t.Errorf("%s: %s outsidePath = %v, want %v", name, item.Label, item.OutsidePath, tc.want[item.Label])
			}
		}
	}
}
