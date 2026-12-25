package roletoolexec

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

func shippedDesktopCommands(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile("../../shared/assemblies/library/skills/computer-vision.tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var tools []struct{ Name, Command string }
	if err := json.Unmarshal(data, &tools); err != nil {
		t.Fatal(err)
	}
	commands := make(map[string][]string, len(tools))
	for _, tool := range tools {
		argv, fault := clisupport.CommandArgv(tool.Command)
		if fault != clisupport.CommandReadable || !clisupport.UsesDesktop(argv) {
			t.Fatalf("shipped tool %s has the wrong managed desktop scope: %s", tool.Name, fault)
		}
		commands[tool.Name] = argv
	}
	return commands
}

func writeExecutable(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

const testDesktopHostworker = `#!/bin/sh
if [ "$1" = -gui-lease-v1 ]; then
  : <&3 || exit 9
  shift
fi
if [ "$2" = desktop-run ] && [ "$#" = 6 ]; then
  [ "$BREANS_DESKTOP_ROLE" = 1 ] && [ "$BREANS_DESKTOP_VERIFIED_NAVIGATION" = observe ] || exit 9
  [ "$3" = -home ] && [ "$5" = -- ] || exit 9
  printf 'signed-desktop|%s' "$6"
  exit
fi
printf '%s|%s|%s|%s' "$0" "$1" "$2" "$3"
`

func signedDesktopRelease(t *testing.T) (root, hostworker, workcore string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	layout := personalupdate.Layout{Home: root}
	if err := layout.Prepare(); err != nil {
		t.Fatal(err)
	}
	manifest := personalrelease.Manifest{Release: "0123456789ab", Serial: 1}
	release := layout.Version(manifest.Release, manifest.Serial)
	if err := os.Mkdir(release, 0o700); err != nil {
		t.Fatal(err)
	}
	hostworker, workcore = filepath.Join(release, "hostworker"), filepath.Join(release, "workcore")
	for _, program := range []struct{ name, script string }{
		{"hostworker", testDesktopHostworker},
		{"workcore", "#!/bin/sh\nexit 9\n"},
	} {
		writeExecutable(t, filepath.Join(release, program.name), program.script)
		sum := sha256.Sum256([]byte(program.script))
		digest := hex.EncodeToString(sum[:])
		name, err := personalrelease.FinalName(program.name+"-"+runtime.GOOS+"-"+runtime.GOARCH, digest)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Files = append(manifest.Files, personalrelease.File{
			Name: name, SHA256: digest, Size: int64(len(program.script)),
		})
	}
	raw, err := personalrelease.EncodeManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := personalrelease.EncodeSignature(ed25519.Sign(priv, raw))
	for name, content := range map[string][]byte{
		"release.json": raw, "release.json.sig": sig, "complete": []byte(filepath.Base(release) + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(release, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry, err := personalrelease.EncodeKeyEntry(personalrelease.Key{N: 1, Pub: pub})
	if err != nil {
		t.Fatal(err)
	}
	oldKeys, oldExecutable := desktopTrustedKeys, selfExecutable
	t.Cleanup(func() {
		desktopTrustedKeys = oldKeys
		selfExecutable = oldExecutable
	})
	desktopTrustedKeys = base64.StdEncoding.EncodeToString([]byte(`{"schema":1,"keys":[` + string(entry) + `]}`))
	selfExecutable = func() (string, error) { return workcore, nil }
	return root, hostworker, workcore
}

func TestManagedDesktopRolesRunThroughTheHostworkerOfTheirRelease(t *testing.T) {
	root, hostworker, workcore := signedDesktopRelease(t)
	tools := shippedDesktopCommands(t)
	// The fake Node observes the bound argv without invoking either real desktop application.
	writeExecutable(t, filepath.Join(root, "node"), `#!/bin/sh
[ "$1" = -e ] || exit 9
[ "$BREANS_DESKTOP_ROLE" = 1 ] || exit 9
exec "$4" -action desktop-run "$3"
`)
	for _, program := range []string{"hostworker", "agent-desktop"} {
		writeExecutable(t, filepath.Join(root, program), "#!/bin/sh\nexit 9\n")
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, test := range []struct{ runner, tool, name, value string }{
		{hostworker, "desktop_call", "argv", `["status"]`},
		{workcore, "desktop_image", "window", "w-synthetic"},
	} {
		selfExecutable = func() (string, error) { return test.runner, nil }
		template := tools[test.tool]
		original := slices.Clone(template)
		argv, err := Argv(template, []Argument{{Name: test.name, Required: true}}, map[string]string{test.name: test.value})
		if err != nil {
			t.Fatal(err)
		}
		var result Result
		var output string
		if test.tool == "desktop_image" {
			result, err = RunImageOutput(t.Context(), root, argv, 10*time.Second)
			output = result.Stdout
		} else {
			result, err = Run(t.Context(), root, argv, 10*time.Second)
			output = result.Output
		}
		if err != nil || result.ExitCode != 0 || output != hostworker+"|-action|desktop-run|"+test.value {
			t.Fatalf("%s: exit=%d, output=%q, err=%v", test.tool, result.ExitCode, output, err)
		}
		if !slices.Equal(template, original) || argv[len(argv)-1] != hostworker {
			t.Fatal("binding must update only the expanded argv")
		}
	}
}

func TestManagedDesktopRolesRejectAnUnverifiedCompanion(t *testing.T) {
	argv := shippedDesktopCommands(t)["desktop_call"]
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string, string)
		want   error
	}{
		{"missing", func(t *testing.T, _, hostworker string) {
			if err := os.Remove(hostworker); err != nil {
				t.Fatal(err)
			}
		}, personalupdate.ErrDamaged},
		{"symlink", func(t *testing.T, root, hostworker string) {
			other := filepath.Join(root, "other-hostworker")
			writeExecutable(t, other, testDesktopHostworker)
			if err := os.Remove(hostworker); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, hostworker); err != nil {
				t.Fatal(err)
			}
		}, personalupdate.ErrLink},
		{"tampered", func(t *testing.T, _, hostworker string) {
			writeExecutable(t, hostworker, strings.Replace(testDesktopHostworker, "printf", "sprint", 1))
		}, personalupdate.ErrDamaged},
		{"group writable", func(t *testing.T, _, hostworker string) {
			if err := os.Chmod(hostworker, 0o720); err != nil {
				t.Fatal(err)
			}
		}, personalupdate.ErrDamaged},
		{"unsigned", func(t *testing.T, _, hostworker string) {
			if err := os.Remove(filepath.Join(filepath.Dir(hostworker), "release.json.sig")); err != nil {
				t.Fatal(err)
			}
		}, personalupdate.ErrTrust},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, hostworker, _ := signedDesktopRelease(t)
			tc.change(t, root, hostworker)
			if _, err := Argv(argv, []Argument{{Name: "argv", Required: true}}, map[string]string{"argv": `["status"]`}); !errors.Is(err, ErrTemplate) || !errors.Is(err, tc.want) {
				t.Fatalf("want template refusal and %v, got %v", tc.want, err)
			}
		})
	}
}

func TestManagedDesktopRolesRequireStaticTemplateAndEmbeddedTrust(t *testing.T) {
	root, _, _ := signedDesktopRelease(t)
	template := shippedDesktopCommands(t)["desktop_call"]
	declared := []Argument{{Name: "argv", Required: true}}
	values := map[string]string{"argv": `["status"]`}
	for _, tc := range []struct {
		name     string
		index    int
		argument string
	}{
		{"script supplied as an argument", 2, "script"},
		{"marker supplied as an argument", 4, "marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := slices.Clone(template)
			changed[tc.index] = "{" + tc.argument + "}"
			if clisupport.UsesDesktop(changed) {
				t.Fatal("dynamic command was classified as a managed desktop template")
			}
			input := map[string]string{"argv": values["argv"], tc.argument: template[tc.index]}
			args := append(slices.Clone(declared), Argument{Name: tc.argument, Required: true})
			if _, err := Argv(changed, args, input); !errors.Is(err, ErrTemplate) {
				t.Fatalf("runtime argument opted into the managed desktop path: %v", err)
			}
		})
	}
	changed := slices.Clone(template)
	changed[2] = "process.exit(0)"
	if _, err := Argv(changed, declared, values); !errors.Is(err, ErrTemplate) {
		t.Fatalf("unknown wrapper passed marker validation: %v", err)
	}
	legacy := []string{"node", "-e", `require("child_process").spawnSync("agent-desktop", ["status"])`, "legacy-role-arg"}
	if got, err := Argv(legacy, nil, nil); err != nil || !slices.Equal(got, legacy) {
		t.Fatalf("an unmarked pinned role changed: %#v %v", got, err)
	}
	desktopTrustedKeys = ""
	if _, err := Argv(template, declared, values); !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), "embedded release trust") {
		t.Fatalf("missing release trust: %v", err)
	}
	other := filepath.Join(root, "workcore")
	writeExecutable(t, other, "#!/bin/sh\nexit 9\n")
	selfExecutable = func() (string, error) { return other, nil }
	if _, err := Argv(template, declared, values); !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), "installed release") {
		t.Fatalf("uninstalled process: %v", err)
	}
}

func TestProtectedDesktopObservationsRunTheSignedLauncherInsteadOfPATH(t *testing.T) {
	root, _, _ := signedDesktopRelease(t)
	writeExecutable(t, filepath.Join(root, "agent-desktop"), "#!/bin/sh\nexit 9\n")
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx := personalupdate.WithDesktopRoleScope(t.Context(), personalupdate.DesktopRoleScope{ObserveOnly: true})
	for _, command := range []string{"list-apps", "list-windows", "snapshot"} {
		out, err := Run(ctx, root, []string{"agent-desktop", command}, 10*time.Second)
		if err != nil || out.ExitCode != 0 || out.Output != "signed-desktop|"+command {
			t.Fatalf("%s did not reach the signed launcher: %+v, %v", command, out, err)
		}
	}
}
