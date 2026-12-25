package workruntime

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// The box of a folder lies beside it in .breans-boxes, named by the folder and the hash of the work id; the branch is box/ and the
// folder name cleaned to lower-case ascii and the hash, and a folder name that no branch name can hold is cleaned for the branch only.
func TestPlanBox(t *testing.T) {
	t.Parallel()
	p := PlanBox("/home/a/shop", "w-1")
	if want := filepath.Join("/home/a", BoxDirName, filepath.Base(p.Path)); p.Path != want || !strings.HasPrefix(filepath.Base(p.Path), "shop-") || len(filepath.Base(p.Path)) != len("shop-")+8 { //nolint:gocritic // the absolute path is a fixed fixture of this test, not a name built from parts
		t.Fatalf("path %q", p.Path)
	}
	if p.Branch != BoxBranchPrefix+filepath.Base(p.Path) {
		t.Fatalf("branch %q for path %q", p.Branch, p.Path)
	}
	if q := PlanBox("/home/a/shop", "w-1"); q != p {
		t.Fatal("the plan is not stable")
	}
	if q := PlanBox("/home/a/shop", "w-2"); q.Path == p.Path || q.Branch == p.Branch {
		t.Fatal("two works share a box")
	}
	odd := PlanBox("/home/a/My proj~1:x..y", "w-1")
	if !strings.HasPrefix(filepath.Base(odd.Path), "My proj~1:x..y-") {
		t.Fatalf("the directory keeps the name: %q", odd.Path)
	}
	if !strings.HasPrefix(odd.Branch, "box/myproj1x.y-") {
		t.Fatalf("branch %q", odd.Branch)
	}
}

// Whatever the folder is called, the branch has the form of the wire, ^box/[a-z0-9][a-z0-9._-]{0,63}$, and is a branch name git takes;
// a name with nothing usable leaves the hash alone.
func TestPlanBoxBranchAlwaysHasTheFormOfTheWire(t *testing.T) {
	t.Parallel()
	form := regexp.MustCompile(`^box/[a-z0-9][a-z0-9._-]{0,63}$`)
	for _, name := range []string{
		".hidden", "-dash", "_under", "..", "a..b", "a...b", "ÉCOLE", "école", "проект", "🙂", "a b", "tab\tname", "new\nline", "UPPER", "x.lock",
		strings.Repeat("n", 255), strings.Repeat(".", 80), strings.Repeat("é", 100), "~^:?*[\\",
	} {
		b := PlanBox("/home/a/"+name, "w-1").Branch
		if !form.MatchString(b) || !workbridgev1.ValidBoxBranch(b) || strings.Contains(b, "..") || strings.HasSuffix(b, ".lock") || strings.HasSuffix(b, ".") {
			t.Errorf("name %.20q: branch %q", name, b)
		}
	}
	hashOnly := PlanBox("/home/a/проект", "w-1").Branch
	if strings.Count(hashOnly, "-") != 0 || len(hashOnly) != len("box/")+8 {
		t.Errorf("a name with nothing usable: %q", hashOnly)
	}
}
