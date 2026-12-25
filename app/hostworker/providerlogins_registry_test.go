package hostworker

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// plOpen opens the registry under root for the executors, with no home directory and no candidates.
func plOpen(t *testing.T, root string, executors ...string) *LoginRegistry {
	t.Helper()
	r, err := OpenLoginRegistry(LoginRegistryConfig{Root: root, Executors: executors, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return r
}

// plDisable disables the logins ids of executor through the domain, as an owner's apply does.
func plDisable(t *testing.T, r *LoginRegistry, opID, executor string, ids ...string) {
	t.Helper()
	err := r.Update(func(reg *providerlogins.Registry) error {
		next, res := providerlogins.Apply(*reg, providerlogins.Op{OperationID: opID, ExpectedRevision: reg.Revision, Executor: executor, Disabled: ids})
		if res.Outcome != providerlogins.OpApplied {
			return errors.New("operation not applied: " + res.Outcome)
		}
		*reg = next
		return nil
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func TestOpenSeedsOneDefaultLoginPerExecutor(t *testing.T) {
	root := t.TempDir()
	r := plOpen(t, root, "claude", "codex")
	logins := r.Snapshot().Logins
	if len(logins) != 2 {
		t.Fatalf("logins = %d, want one default per executor", len(logins))
	}
	for _, l := range logins {
		if l.Kind != providerlogins.KindDefault || !l.Enabled || l.Generation != 1 || !providerlogins.ValidID(l.ID) {
			t.Fatalf("default login = %+v", l)
		}
	}
	info, err := os.Stat(filepath.Join(root, loginRegistryName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("registry file mode %v, err %v; want 0600", info.Mode().Perm(), err)
	}
	if n := len(plOpen(t, root, "claude", "codex").Snapshot().Logins); n != 2 {
		t.Fatalf("a second start made %d logins, want 2", n)
	}
}

// The primary account, the program's own command, can only be switched off (IMPL-087 D-192): a removal of it is rejected and it is still
// there after a restart.
func TestDefaultLoginCannotBeRemoved(t *testing.T) {
	root := t.TempDir()
	r := plOpen(t, root, "claude")
	id := r.Logins("claude")[0].ID
	err := r.Update(func(reg *providerlogins.Registry) error {
		_, res := providerlogins.Apply(*reg, providerlogins.Op{OperationID: "rm-1", ExpectedRevision: reg.Revision, Executor: "claude", Remove: []string{id}})
		if res.Outcome != providerlogins.OpRejected {
			return errors.New("removal of the default login was not rejected")
		}
		return errNoChange
	})
	if err != nil && !errors.Is(err, errNoChange) {
		t.Fatal(err)
	}
	if got := plOpen(t, root, "claude").Logins("claude"); len(got) != 1 || got[0].ID != id {
		t.Fatalf("after restart logins = %+v, want the default login", got)
	}
}

// A full list of an older release that lost its primary gets the primary back, switched off, at the next start (IMPL-087 r2 F06): the spare
// of the lowest priority (the last switched-off one) gives up its place, and the list stays within the bound.
func TestAFullListWithoutThePrimaryGetsItBack(t *testing.T) {
	root := t.TempDir()
	r := plOpen(t, root, "claude")
	var off string
	err := r.Update(func(reg *providerlogins.Registry) error {
		reg.Logins = nil
		for i := range providerlogins.MaxLogins {
			id := strings.Repeat(string(rune('0'+i)), 32)
			l := providerlogins.Login{ID: id, Executor: "claude", Kind: providerlogins.KindCommand, Label: "claude-" + string(rune('a'+i)), Generation: 1, Enabled: i != 2 && i != 5}
			if !l.Enabled {
				off = id
			}
			reg.Logins = append(reg.Logins, l)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := plOpen(t, root, "claude").Logins("claude")
	if len(got) != providerlogins.MaxLogins {
		t.Fatalf("logins after the restore = %d, want %d", len(got), providerlogins.MaxLogins)
	}
	primary := got[len(got)-1]
	if primary.Kind != providerlogins.KindDefault || primary.Enabled {
		t.Fatalf("restored primary = %+v, want the default login switched off", primary)
	}
	for _, l := range got {
		if l.ID == off {
			t.Fatalf("the last switched-off spare %s kept its place; the restore dropped another one", off)
		}
	}
}

func TestUpdatePersistsAndAnotherStartReadsIt(t *testing.T) {
	root := t.TempDir()
	r := plOpen(t, root, "claude")
	plDisable(t, r, "dis-1", "claude", r.Logins("claude")[0].ID)
	reopened := plOpen(t, root, "claude")
	snap := reopened.Snapshot()
	if snap.Revision != 1 || snap.Logins[0].Enabled {
		t.Fatalf("reopened revision %d enabled %t; want revision 1 and disabled", snap.Revision, snap.Logins[0].Enabled)
	}
	if tmp, _ := filepath.Glob(filepath.Join(root, "*.tmp")); len(tmp) != 0 {
		t.Fatalf("temporary files left behind: %v", tmp)
	}
}

func TestFailedUpdateChangesNothingInMemoryOrOnDisk(t *testing.T) {
	root := t.TempDir()
	r := plOpen(t, root, "claude")
	before, err := os.ReadFile(filepath.Join(root, loginRegistryName))
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("refused")
	if err := r.Update(func(reg *providerlogins.Registry) error {
		reg.Revision = 99
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("update error = %v, want the refusal", err)
	}
	if got := r.Snapshot().Revision; got != 0 {
		t.Fatalf("revision after refused update = %d, want 0", got)
	}
	after, err := os.ReadFile(filepath.Join(root, loginRegistryName))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("file changed by a refused update: %v", err)
	}
}

func TestUnwritableStateRootRefusesChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into read-only directories")
	}
	root := t.TempDir()
	r := plOpen(t, root, "claude")
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	err := r.Update(func(reg *providerlogins.Registry) error {
		reg.Revision = 5
		return nil
	})
	if err == nil {
		t.Fatal("update in an unwritable state root succeeded")
	}
	if got := r.Snapshot().Revision; got != 0 {
		t.Fatalf("revision = %d after a failed write, want 0", got)
	}
}

func TestDamagedFileIsMovedAsideAndLogHasNoPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, loginRegistryName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	r, err := OpenLoginRegistry(LoginRegistryConfig{Root: root, Executors: []string{"codex"}, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatalf("open over a damaged file: %v", err)
	}
	if b, err := os.ReadFile(path + ".bad"); err != nil || string(b) != "{not json" {
		t.Fatalf("damaged file not kept as .bad: %v", err)
	}
	if n := len(r.Logins("codex")); n != 1 {
		t.Fatalf("logins after a damaged start = %d, want the default", n)
	}
	if logs.Len() == 0 {
		t.Fatal("no warning for the damaged file")
	}
	if strings.Contains(logs.String(), root) {
		t.Fatalf("warning names a path: %s", logs.String())
	}
}

func TestFileBreakingTheRulesCountsAsDamaged(t *testing.T) {
	root := t.TempDir()
	salt, err := randomHex(loginSaltBytes)
	if err != nil {
		t.Fatal(err)
	}
	id, err := randomHex(16)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(providerLoginsFile{Version: loginRegistryVersion, Salt: salt, Registry: providerlogins.Registry{
		Logins: []providerlogins.Login{{ID: id, Executor: "claude", Kind: providerlogins.KindCommand, Label: "bad label/x", Generation: 1, Enabled: true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, loginRegistryName)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	r := plOpen(t, root, "claude")
	if _, err := os.Stat(path + ".bad"); err != nil {
		t.Fatalf("a label outside the rules was not moved aside: %v", err)
	}
	if got := r.Logins("claude"); len(got) != 1 || got[0].Kind != providerlogins.KindDefault {
		t.Fatalf("logins = %+v, want the default alone", got)
	}
}

func TestAnotherRegistryReadsAChangeMadeElsewhere(t *testing.T) {
	root := t.TempDir()
	a := plOpen(t, root, "claude")
	b := plOpen(t, root, "claude")
	plDisable(t, a, "dis-2", "claude", a.Logins("claude")[0].ID)
	if got := b.Snapshot().Revision; got != 1 {
		t.Fatalf("other registry revision = %d, want 1 after the change", got)
	}
}

func TestSnapshotSharesNoStorageWithRegistry(t *testing.T) {
	r := plOpen(t, t.TempDir(), "claude")
	snap := r.Snapshot()
	snap.Logins[0].Label = "changed"
	snap.Health["x"] = providerlogins.Health{}
	if got := r.Snapshot(); got.Logins[0].Label == "changed" || len(got.Health) != 0 {
		t.Fatalf("a snapshot changed the registry: %+v", got)
	}
}
