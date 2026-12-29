package variablerun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVariableDarwinRules(t *testing.T) {
	t.Setenv("SAMPLE", canary)
	for _, policy := range []struct {
		anyAddress  bool
		proxy, rule string
	}{{false, "", ""}, {false, "127.0.0.1:49152", `(remote tcp "localhost:49152")`}, {true, "", `(remote ip "*:*")`}} {
		cmd := guard(t.Context(), "/helper", "/root", policy.proxy, policy.anyAddress)
		args := strings.Join(cmd.Args, " ")
		if strings.Contains(args, "network-outbound") != (policy.rule != "") || !strings.Contains(args, policy.rule) || strings.Count(args, "file-write*") != 1 || !strings.Contains(args, `file-write* (subpath (param "RUN"))`) || strings.Contains(args, "trustd") != policy.anyAddress || strings.Contains(args+strings.Join(cmd.Env, " "), canary) {
			t.Fatal("unsafe profile")
		}
	}
}

func TestVariableDarwinCleanupUsesPrivateFolder(t *testing.T) {
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(temp, folderPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepare(t.Context(), root, ""); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "work"))
	t.Setenv("HOME", filepath.Join(temp, "home"))
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	if _, err := enter(request{}); err == nil {
		t.Fatal("accepted a home outside the private folder")
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	leave, err := enter(request{})
	if err != nil {
		t.Fatal(err)
	}
	outside := write(t, filepath.Join(temp, "outside"), "untouched", 0o600)
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "tmp", "closed", "file"), "test", 0o600)
	if err := os.Chmod(filepath.Join(root, "tmp", "closed"), 0); err != nil {
		t.Fatal(err)
	}
	leave()
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("private folder left behind")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("cleanup followed a link")
	}
}
