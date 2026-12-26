package workruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// folderRig is a fake home directory with the directories the policy protects.
type folderRig struct {
	root   string
	home   string
	data   string
	policy FolderPolicy
}

// newFolderRig builds ROOT/home with .ssh, Library, .claude and projects, ROOT/data for the work core, and a policy.
func newFolderRig(t *testing.T) folderRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := folderRig{root: root, home: filepath.Join(root, "home"), data: filepath.Join(root, "data")}
	for _, d := range []string{".ssh", "Library/Caches", ".claude", "proj/sub", "other", "data"} {
		dir := filepath.Join(r.home, d)
		if d == "data" {
			dir = r.data
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.policy = FolderPolicy{
		Home:      r.home,
		Protected: []string{filepath.Join(r.home, ".ssh"), filepath.Join(r.home, "Library"), filepath.Join(r.home, ".claude"), filepath.Join(r.home, ".codex"), r.data},
		UID:       os.Getuid(),
	}
	return r
}

// TestCheckFolderRules walks N5 and D10: a project folder inside the home directory passes, and the home directory, its
// parents, the protected directories and what lies in them, another work's folder, a symbolic link to a protected
// directory, a file and a path that is not there are refused with a reason that names no path.
func TestCheckFolderRules(t *testing.T) {
	r := newFolderRig(t)
	proj := filepath.Join(r.home, "proj")
	file := filepath.Join(r.home, "proj", "a.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(r.home, "proj", "to-ssh")
	if err := os.Symlink(filepath.Join(r.home, ".ssh"), link); err != nil {
		t.Fatal(err)
	}
	okLink := filepath.Join(r.root, "alias")
	if err := os.Symlink(proj, okLink); err != nil {
		t.Fatal(err)
	}

	if got, err := CheckFolder(proj, r.policy, nil); err != nil || got != proj {
		t.Fatalf("a project folder: %q, %v", got, err)
	}
	if got, err := CheckFolder(okLink, r.policy, nil); err != nil || got != proj {
		t.Fatalf("a link to a project folder resolves to %q, %v; want %q", got, err, proj)
	}
	cases := []struct {
		name, path, reason string
		others             []string
	}{
		{"relative", "proj", FolderNotAbsolute, nil},
		{"empty", "", FolderNotAbsolute, nil},
		{"missing", filepath.Join(r.home, "nope"), FolderNotFound, nil},
		{"a file", file, FolderNotDir, nil},
		{"the home directory", r.home, FolderHome, nil},
		{"a parent of the home directory", r.root, FolderHome, nil},
		{"the root", "/", FolderHome, nil},
		{"the ssh directory", filepath.Join(r.home, ".ssh"), FolderProtected, nil},
		{"inside Library", filepath.Join(r.home, "Library", "Caches"), FolderProtected, nil},
		{"the CLI directory", filepath.Join(r.home, ".claude"), FolderProtected, nil},
		{"the data directory", r.data, FolderProtected, nil},
		{"a link to a protected directory", link, FolderProtected, nil},
		{"the folder of another work", proj, FolderOverlap, []string{proj}},
		{"inside another work's folder", filepath.Join(proj, "sub"), FolderOverlap, []string{proj}},
		{"around another work's folder", proj, FolderOverlap, []string{filepath.Join(proj, "sub")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := CheckFolder(c.path, r.policy, c.others)
			var fe *FolderError
			if !errors.As(err, &fe) || fe.Reason != c.reason || got != "" {
				t.Fatalf("got %q, %v; want reason %s", got, err, c.reason)
			}
			if strings.Contains(err.Error(), r.root) {
				t.Fatalf("the error names the path: %v", err)
			}
		})
	}
	other := r.policy
	other.UID++
	if _, err := CheckFolder(proj, other, nil); err == nil || !strings.Contains(err.Error(), FolderNotOwned) {
		t.Fatalf("a folder of another user: %v", err)
	}
}

// TestCheckFolderComparesByIdentity checks that a different spelling of a protected directory on a case-insensitive
// disk does not pass.
func TestCheckFolderComparesByIdentity(t *testing.T) {
	r := newFolderRig(t)
	upper := filepath.Join(r.home, ".SSH")
	if _, err := os.Stat(upper); err != nil {
		t.Skip("the disk is case-sensitive")
	}
	if _, err := CheckFolder(upper, r.policy, nil); err == nil || !strings.Contains(err.Error(), FolderProtected) {
		t.Fatalf("another spelling of .ssh: %v", err)
	}
}

// memFolders is an in-memory FolderStore.
type memFolders struct {
	mu          sync.Mutex
	store       *memStore
	guardReader workstate.PolicyRevisionHistoryReader
	// beforeApply, when set, runs after the first check of a folder and before the registration is written, so a test
	// can change the disk in between.
	beforeApply func()
	paths       map[string]string
	modes       map[string]string
	containers  map[string]string
	others      map[string][]string
}

type memFolderHistory struct{ revision string }

func (h memFolderHistory) WorkConfigRevisions(context.Context, string) ([]string, error) {
	if h.revision == "" {
		return nil, nil
	}
	return []string{h.revision}, nil
}

func (memFolderHistory) PolicyRegistrationHistory(context.Context, string) ([]workstate.ServicePolicyRegistration, error) {
	return nil, nil
}

// newMemFolders returns an empty store.
func newMemFolders() *memFolders {
	return &memFolders{paths: map[string]string{}, modes: map[string]string{}, containers: map[string]string{}, others: map[string][]string{}}
}

// SetFolder stores a folder.
func (m *memFolders) SetFolder(_ context.Context, workID, path, mode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.paths[workID], m.modes[workID] = path, mode
	return nil
}

// ApplyWithFolder applies the transition to the store of the fake and runs the folder step inside the transition,
// so a failing step leaves no state, no receipt and no folder, and a replay runs no step, as the real store does.
func (m *memFolders) ApplyWithFolder(
	ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition,
	mode string, check func([]string) (string, error), validateSelection func(path, mode string, found bool) error, guard workstate.WorkRegistrationGuard,
) (workstate.Receipt, work.State, error) {
	if m.beforeApply != nil {
		m.beforeApply()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var (
		claimed string
		ran     bool
	)
	wrapped := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, evs, outs, err := fn(s)
		if err != nil {
			return next, evs, outs, err
		}
		if validateSelection != nil {
			chosenPath, chosenMode := m.paths[workID], m.modes[workID]
			_, found := m.modes[workID]
			if err := validateSelection(chosenPath, chosenMode, found); err != nil {
				return s, nil, nil, err
			}
		}
		if guard != nil {
			queued := false
			for _, p := range m.store.outbox.pending {
				queued = queued || (p.WorkID == workID && p.Outgoing.Kind == outgoingRegister)
			}
			reader := m.guardReader
			if reader == nil {
				reader = memFolderHistory{revision: s.Work.ConfigRevision}
			}
			if err := guard(ctx, reader, queued); err != nil {
				return s, nil, nil, err
			}
		}
		if mode == workbridgev1.WorkspaceRead || mode == workbridgev1.WorkspaceWrite {
			others := append([]string(nil), m.others[workID]...)
			for id, p := range m.paths {
				if id != workID && p != "" && m.modes[id] != workbridgev1.WorkspaceNone {
					others = append(others, p)
				}
			}
			if claimed, err = check(others); err != nil {
				return s, nil, nil, err
			}
		}
		ran = true
		return next, evs, outs, nil
	}
	rec, st, err := m.store.Apply(ctx, workID, commandID, fingerprint, wrapped)
	if err == nil && ran {
		switch mode {
		case workbridgev1.WorkspaceNone:
			m.paths[workID], m.modes[workID] = "", mode
		case workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite:
			m.paths[workID], m.modes[workID] = claimed, mode
		}
	}
	return rec, st, err
}

// FolderToken names a path by a fixed prefix and the path, which is enough to tell two folders apart in a test.
func (m *memFolders) FolderToken(_ context.Context, realPath string) (string, error) {
	return "token:" + realPath, nil
}

// Folder returns a stored folder.
func (m *memFolders) Folder(_ context.Context, workID string) (path, mode string, found bool, err error) {
	mode, ok := m.modes[workID]
	return m.paths[workID], mode, ok, nil
}

// WorkByContainer returns the work of a container id.
func (m *memFolders) WorkByContainer(_ context.Context, id string) (workID string, found bool, err error) {
	w, ok := m.containers[id]
	return w, ok, nil
}

// OtherFolders returns the folders other registered works hold.
func (m *memFolders) OtherFolders(_ context.Context, workID string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]string(nil), m.others[workID]...)
	for id, p := range m.paths {
		if id != workID && p != "" && m.modes[id] != workbridgev1.WorkspaceNone {
			out = append(out, p)
		}
	}
	return out, nil
}

// TestWorkspaceChecksTheFolderAtEveryRun checks N6 and the symbolic-link race: the answer is the real path, and a
// folder that was swapped for a link to a protected directory after the registration is refused at the next run.
func TestWorkspaceChecksTheFolderAtEveryRun(t *testing.T) {
	r := newFolderRig(t)
	proj := filepath.Join(r.home, "proj")
	alias := filepath.Join(r.root, "alias")
	if err := os.Symlink(proj, alias); err != nil {
		t.Fatal(err)
	}
	folders := newMemFolders()
	_ = folders.SetFolder(context.Background(), "w1", alias, workbridgev1.WorkspaceWrite)
	_ = folders.SetFolder(context.Background(), "w2", "", workbridgev1.WorkspaceNone)
	folders.containers["c-1"] = "w1"
	uc := NewWorkspace(folders, r.policy)
	ctx := context.Background()

	got, err := uc.Execute(ctx, WorkspaceRequest{ContainerID: "c-1"})
	if err != nil || got.RealPath != proj || got.Mode != workbridgev1.WorkspaceWrite {
		t.Fatalf("answer = %+v, %v; want the real path %q and write", got, err, proj)
	}
	folders.containers["c-2"] = "w2"
	if none, err := uc.Execute(ctx, WorkspaceRequest{ContainerID: "c-2"}); err != nil || none.Mode != workbridgev1.WorkspaceNone || none.RealPath != "" {
		t.Fatalf("a work without a folder: %+v, %v", none, err)
	}
	folders.containers["c-3"] = "w3"
	if none, err := uc.Execute(ctx, WorkspaceRequest{ContainerID: "c-3"}); err != nil || none.Mode != workbridgev1.WorkspaceNone {
		t.Fatalf("a work without a row: %+v, %v", none, err)
	}
	for _, id := range []string{"", "unknown"} {
		if _, err := uc.Execute(ctx, WorkspaceRequest{ContainerID: id}); !errors.Is(err, ErrNoFolder) {
			t.Fatalf("container %q: %v", id, err)
		}
	}

	// The link is swapped after the registration.
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(r.home, ".ssh"), alias); err != nil {
		t.Fatal(err)
	}
	got, err = uc.Execute(ctx, WorkspaceRequest{ContainerID: "c-1"})
	var fe *FolderError
	if !errors.As(err, &fe) || fe.Reason != FolderProtected || got.RealPath != "" {
		t.Fatalf("after the swap: %+v, %v; want a refusal without a path", got, err)
	}

	// Another work's folder is checked against the others at the run too.
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(proj, alias); err != nil {
		t.Fatal(err)
	}
	folders.others["w1"] = []string{filepath.Join(proj, "sub")}
	if _, err := uc.Execute(ctx, WorkspaceRequest{ContainerID: "c-1"}); !errors.As(err, &fe) || fe.Reason != FolderOverlap {
		t.Fatalf("overlap at the run: %v", err)
	}
}

// TestCheckFolderRefusesASystemDirectory checks that a folder under a system directory is refused at once with the fixed
// reason system_directory and no path, and that the same folder passes when the policy has no system roots.
func TestCheckFolderRefusesASystemDirectory(t *testing.T) {
	r := newFolderRig(t)
	proj := filepath.Join(r.home, "proj")
	if !orch.InSystemDirectory(proj) {
		t.Skip("the temporary directory of this machine is not a system directory")
	}
	system := r.policy
	system.SystemRoots = orch.SystemDirectories()
	_, err := CheckFolder(proj, system, nil)
	var fe *FolderError
	if !errors.As(err, &fe) || fe.Reason != "system_directory" || strings.Contains(err.Error(), r.root) {
		t.Fatalf("system folder: %v", err)
	}
	if got, err := CheckFolder(proj, r.policy, nil); err != nil || got != proj {
		t.Fatalf("without system roots: %q, %v", got, err)
	}
}

func TestCloudDriveExceptionOnlyAppliesToDeskChildren(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(home, "Library")
	icloud := filepath.Join(library, "Mobile Documents", "com~apple~CloudDocs")
	provider := filepath.Join(library, "CloudStorage", "OneDrive")
	works := []string{filepath.Join(icloud, "Prices"), filepath.Join(provider, "Contracts")}
	pol := FolderPolicy{Home: home, UID: os.Getuid(), Protected: []string{library}}
	for _, path := range works {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := CheckDeskFolder(path, pol); err != nil || got != path {
			t.Fatalf("desk rejected %q: %q %v", path, got, err)
		}
		if _, err := CheckFolder(path, pol, nil); err == nil {
			t.Fatalf("work accepted %q", path)
		}
	}
	for _, path := range []string{library, filepath.Dir(icloud), icloud, filepath.Dir(provider), provider} {
		if _, err := CheckDeskFolder(path, pol); err == nil {
			t.Fatalf("desk accepted a root: %q", path)
		}
	}
	alias := filepath.Join(provider, "Outside")
	if err := os.Symlink(library, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckDeskFolder(alias, pol); err == nil {
		t.Fatal("desk accepted a symlink outside the provider")
	}
}
