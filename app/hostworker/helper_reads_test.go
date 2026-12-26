package hostworker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

func TestHelperFilesAndCommandsNeedEvidence(t *testing.T) {
	folder := t.TempDir()
	put(t, folder, "make.py", []byte("print(1)"))
	if err := os.Symlink(t.TempDir(), filepath.Join(folder, "away")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		cmd     string
		foreign bool
	}{
		{"python3 make.py", false},
		{"/bin/zsh -lc 'ls -la && cat make.py'", false},
		{"cat > out/index.html <<'HTML'\n<div>$1</div>\nHTML", false},
		{"cat " + filepath.Join(folder, "make.py"), false},
		{"mkdir -p out && cat <<'END' > out/index.html\n<div>Hello</div>\nEND", false},
		{"cat /etc/hosts", true},
		{"cat away/document", true},
		{"cat ../document", true},
		{"cat ./make.py && cat $(pwd)/../document", true},
		{"unknown-tool", true},
	} {
		reads := &helperReads{folder: folder}
		if !*reads.report() {
			t.Fatal("unobserved run passed")
		}
		reads.Command(test.cmd)
		reads.File("make.py")
		reads.Complete()
		if got := *reads.report(); got != test.foreign {
			t.Errorf("%q foreign=%v", test.cmd, got)
		}
	}
}

func TestHelperStatusMarksOnlyForeignReports(t *testing.T) {
	for _, test := range []struct {
		status string
		mark   *bool
		want   bool
	}{
		{loopv1.HelperCompleted, new(false), false},
		{loopv1.HelperCompleted, new(true), true},
		{loopv1.HelperCompleted, nil, true},
		{loopv1.HelperDelivering, new(true), true},
		{loopv1.HelperPending, nil, false},
	} {
		got := helperToolResult(loopv1.ActReceipt{Status: loopv1.ActApplied, HelperStatus: test.status, HelperReadForeign: test.mark})
		if got.Foreign != test.want {
			t.Errorf("%s foreign=%v", test.status, got.Foreign)
		}
	}
}

type pageLink struct {
	ports.HostLink
	recordingHelpLink
}

type pageFactory struct {
	helperProductTools
	ports.ComputerHelpServerFactory
	grant *ports.HelperPages
}

func (f *pageFactory) StartComputerHelp(_ context.Context, _ bool, pages *ports.HelperPages, _ func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ports.ToolSession, error) {
	f.grant = pages
	return plainSession{}, nil
}

func TestOnlyOwnerHelperGetsPages(t *testing.T) {
	for _, name := range []string{"ordinary", "long", "observer", "shared", "other", "work", "no folder"} {
		env := jobEnvelope("a", "chat", 1)
		env.SelectedRoute = &orch.ProviderRoute{CredentialOwnerID: "owner"}
		env.Authority.RequesterID = "owner"
		f := &pageFactory{}
		w := &Worker{cfg: Config{Personal: true, ToolServers: f}, link: &pageLink{}}
		a := &attempt{env: env, helperFolder: &orch.WorkspaceProfile{Folder: t.TempDir()}}
		switch name {
		case "ordinary":
			a.env.Payload.LoopParent.Job = nil
		case "observer":
			a.env.Payload.ObserveOnly = true
		case "shared":
			w.cfg.Personal = false
		case "other":
			a.env.Authority.RequesterID = "other"
		case "work":
			a.env.Payload.LoopParent = nil
		case "no folder":
			a.helperFolder = nil
		}
		turn := ports.Turn{HelperReads: &helperReads{}}
		_, err := w.computerHelp(t.Context(), a, &turn)
		want := name == "ordinary" || name == "long"
		if err != nil || (f.grant != nil) != want || turn.HelperPages != want || turn.AdmitsToolImages() != want || strings.Contains(turn.SystemPrompt, "page_look") != want {
			t.Fatalf("%s: pages=%v, grant=%v, prompt=%q, err=%v", name, turn.HelperPages, f.grant != nil, turn.SystemPrompt, err)
		}
	}
}
