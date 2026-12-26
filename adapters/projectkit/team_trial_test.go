package projectkit

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestTeamTrialDoesNotInstallOrOpenAPage(t *testing.T) {
	t.Parallel()
	kit := &Kit{Trial: true}
	for _, req := range []projectjobs.Request{{Kind: projectjobs.KindPrepare}, {Kind: projectjobs.KindLook}} {
		out := kit.Do(t.Context(), req, projectjobs.Files{Log: filepath.Join(t.TempDir(), "log")})
		if out.Reason == "" || out.Detail != work.TrialRefusal {
			t.Fatalf("%+v: %+v", req, out)
		}
	}
}

func TestTeamTrialRunsLocalChecksWithoutPreparingDependencies(t *testing.T) {
	p := newProject(t)
	p.write(p.a, map[string]string{"test.js": `console.log("cart is empty: ok")`})
	p.kit.Trial = true
	out, log := p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: "test"})
	if out.Reason != "" || out.ExitCode != 0 || !strings.Contains(log, "cart is empty: ok") || strings.Contains(log, "npm ci") {
		t.Fatalf("local trial check: %+v\n%s", out, log)
	}
}
