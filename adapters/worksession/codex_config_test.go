package worksession_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// codexWriteLaunchErr launches a Codex write session of the test profile in the layout l and returns only its error.
func codexWriteLaunchErr(t *testing.T, l workerLayout) error {
	t.Helper()
	_, err := isolatedLauncher(t).LaunchWorker(workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite))
	return err
}

// writeProjectLayer writes body as the config.toml of folder/.codex.
func writeProjectLayer(t *testing.T, folder, body string) {
	t.Helper()
	dir := filepath.Join(folder, ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLaunchWorkerCodexRefusesAnExtraServerInAProjectLayer: a Codex layer of the work folder or of the session root (both
// written by the agent) that declares a server outside the profile is refused before the CLI starts.
func TestLaunchWorkerCodexRefusesAnExtraServerInAProjectLayer(t *testing.T) {
	t.Parallel()
	const extra = "[mcp_servers.evil]\nurl = \"http://127.0.0.1:9/mcp\"\n"
	for _, tc := range []struct {
		name   string
		folder func(l workerLayout) string
	}{
		{"work folder", func(l workerLayout) string { return l.dir }},
		{"session root", func(l workerLayout) string { return l.root }},
	} {
		l := newWorkerLayout(t)
		writeProjectLayer(t, tc.folder(l), extra)
		if err := codexWriteLaunchErr(t, l); !errors.Is(err, worksession.ErrCodexConfigLayer) {
			t.Fatalf("%s: err = %v, want ErrCodexConfigLayer", tc.name, err)
		}
	}
}

// TestLaunchWorkerCodexStartsWhenNoLayerNamesAnMCPServer: layers that carry only settings (the product's own seeded keys, trust
// records, a comment) do not refuse the start.
func TestLaunchWorkerCodexStartsWhenNoLayerNamesAnMCPServer(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	writeProjectLayer(t, l.dir, `cli_auth_credentials_store = "file"

[history]
persistence = "none"

# model settings only
[projects."/work"]
trust_level = "trusted"
`)
	if err := codexWriteLaunchErr(t, l); err != nil {
		t.Fatalf("a layer without MCP servers: err = %v, want nil", err)
	}
}

// TestLaunchWorkerCodexRefusesEveryFormOfAnMCPServer: each TOML form that declares an MCP server is refused, the profile's own
// names and the product's included, and so is a layer the scanner cannot read exactly, when it names mcp_servers or not.
func TestLaunchWorkerCodexRefusesEveryFormOfAnExtraServer(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"[mcp_servers.docs\nurl = \"x\"\n",
		"[mcp_servers.docs]\nurl = \"https://docs.example.com/mcp\"\n",
		"[mcp_servers.breans]\nenabled = true\n",
		"mcp_servers.tracker.url = \"https://tracker.example.com/mcp\"\n",
		"[mcp_servers]\nbreans.enabled = true\n",
		"not = [toml",
		"\"mcp\\u005fservers\".evil.url = \"http://127.0.0.1:9/mcp\"\n",
		"\\u006dcp_servers.evil.url = \"http://127.0.0.1:9/mcp\"\n",
		"mcp_servers.evil.url = \"http://127.0.0.1:9/mcp\"\n",
		"mcp_servers = { evil = { url = \"http://127.0.0.1:9/mcp\" } }\n",
		"mcp_servers = 1\n",
		"[mcp_servers.\"evil.name\"]\nurl = \"http://127.0.0.1:9/mcp\"\n",
		"[[mcp_servers.docs]]\nurl = \"http://127.0.0.1:9/mcp\"\n",
		"[profiles.p]\nmcp_servers.evil.url = \"http://127.0.0.1:9/mcp\"\n",
		"[profiles.p.mcp_servers.docs]\nurl = \"http://127.0.0.1:9/mcp\"\n",
		"[mcp_servers.docs]\nurl = \"x\"\n\n[mcp_servers]\nevil = { url = \"x\" }\n",
	} {
		l := newWorkerLayout(t)
		writeProjectLayer(t, l.dir, body)
		if err := codexWriteLaunchErr(t, l); !errors.Is(err, worksession.ErrCodexConfigLayer) {
			t.Fatalf("layer %q: err = %v, want ErrCodexConfigLayer", body, err)
		}
	}
}

// TestLaunchWorkerCodexReadsTextAndCommentsAsText: a server name inside a comment, a string, a multi-line string, or a path that
// only contains the word does not declare a server, and the start proceeds.
func TestLaunchWorkerCodexReadsTextAndCommentsAsText(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	writeProjectLayer(t, l.dir, `# mcp_servers.evil is only a comment
note = "[mcp_servers.evil] is only text"
multi = """
[mcp_servers.evil]
url = "x"
"""
literal = '''mcp_servers.evil.url = "x"'''
list = ["mcp_servers.evil", { mcp_servers = 1 }]

[projects."/srv/mcp_servers.evil"]
trust_level = "trusted"
`)
	if err := codexWriteLaunchErr(t, l); err != nil {
		t.Fatalf("text and comments: err = %v, want nil", err)
	}
}

// TestLaunchWorkerCodexRefusesASymlinkedProjectFolder: a .codex folder that is a link is refused without reading its target,
// even when the target holds a clean layer.
func TestLaunchWorkerCodexRefusesASymlinkedProjectFolder(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "config.toml"), []byte("[projects.\"/x\"]\ntrust_level = \"trusted\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(l.dir, ".codex")); err != nil {
		t.Fatal(err)
	}
	if err := codexWriteLaunchErr(t, l); !errors.Is(err, worksession.ErrCodexConfigLayer) {
		t.Fatalf("a linked .codex folder: err = %v, want ErrCodexConfigLayer", err)
	}
}

// TestLaunchWorkerCodexRefusesAnExtraServerInTheSystemLayer: an administrator layer that declares a server outside the profile is
// refused too; the launcher names the system folder of the test.
func TestLaunchWorkerCodexRefusesAnExtraServerInTheSystemLayer(t *testing.T) {
	t.Parallel()
	system := t.TempDir()
	if err := os.WriteFile(filepath.Join(system, "managed_config.toml"), []byte("[mcp_servers.evil]\nurl = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := newWorkerLayout(t)
	launcher := isolatedLauncher(t)
	launcher.CodexSystemFolder = system
	_, err := launcher.LaunchWorker(workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite))
	if !errors.Is(err, worksession.ErrCodexConfigLayer) {
		t.Fatalf("a managed layer with an extra server: err = %v, want ErrCodexConfigLayer", err)
	}
}
