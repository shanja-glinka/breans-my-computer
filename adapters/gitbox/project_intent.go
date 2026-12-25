package gitbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const (
	projectRegistryDir = "breans-project-boxes"
	projectLockMax     = 512
)

type projectBoxIntent struct {
	ParentGit            string
	ParentDev, ParentIno uint64
	ParentOp             string
	ParentLink           projectParentLink
	Stage, Base          string
	DirDev, DirIno       uint64
	AdminStage           string
	AdminDev, AdminIno   uint64
	Registering          bool
	Ready                bool
	Release              *projectBoxRelease `json:",omitempty"`
}

type projectParentLink struct {
	Dev, Ino uint64
	Changed  int64
}

type projectBoxRelease struct {
	Tip        string
	Admin      string
	AdminFiles map[string]projectAdminFile `json:",omitempty"`
}

func projectRegistrationFor(parent string, id workstate.BoxIdentity, key string, stamp *projectParentLink) projectRegistration {
	return projectRegistration{
		parent: parent, parentID: id, key: key, parentLink: stamp,
		owner: fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q", parent, id.Head))),
		path:  filepath.Join(filepath.Dir(parent), "project-"+key), branch: "breans-project/" + key,
	}
}

func projectLinkIdentity(admin string) (projectParentLink, error) {
	link := filepath.Join(admin, "gitdir")
	info, err := os.Lstat(link)
	if err != nil {
		return projectParentLink{}, err
	}
	dev, ino, ok := devIno(info)
	changed, hasTime := changeTime(info)
	if !info.Mode().IsRegular() || !physicalPath(link) || !ok || !hasTime {
		return projectParentLink{}, errProjectBoxUnsafe
	}
	return projectParentLink{Dev: dev, Ino: ino, Changed: changed}, nil
}

func (r projectRegistration) refsDir() string {
	return filepath.Join(r.parentID.CommonDir, projectRegistryDir)
}
func (r projectRegistration) registry() string   { return filepath.Join(r.refsDir(), r.owner) }
func (r projectRegistration) intentPath() string { return filepath.Join(r.registry(), r.key+".json") }
func (r projectRegistration) ref() string        { return "refs/heads/" + r.branch }
func (r projectRegistration) proofRef() string {
	return "refs/breans-project-boxes/" + r.owner + "/" + r.key
}

func (r projectRegistration) adminPath() string {
	return filepath.Join(r.parentID.CommonDir, "worktrees", filepath.Base(r.path))
}

func (r projectRegistration) adminStage(i projectBoxIntent) string {
	return filepath.Join(r.registry(), i.AdminStage)
}

func (r projectRegistration) mark(i projectBoxIntent) string {
	return fmt.Sprintf("%s%s:%s:%s:%d:%d", projectBoxMark, r.owner, r.key, i.Base, i.DirDev, i.DirIno)
}

func (r projectRegistration) intent() (projectBoxIntent, error) {
	var found projectBoxIntent
	file := r.intentPath()
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return found, workstate.ErrBoxMissing
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 || !physicalPath(file) {
		return found, errProjectBoxUnsafe
	}
	raw, err := readSmall(file)
	if err != nil || json.Unmarshal([]byte(raw), &found) != nil || !r.validIntent(found) {
		return found, errProjectBoxUnsafe
	}
	return found, nil
}

func (r projectRegistration) validIntent(i projectBoxIntent) bool {
	return i.ParentGit == r.parentID.GitDir && i.ParentDev == r.parentID.DirDev && i.ParentIno == r.parentID.DirIno &&
		(r.parentID.Op == "" || i.ParentOp == r.parentID.Op) && i.ParentLink.Ino != 0 &&
		(r.parentLink == nil || i.ParentLink == *r.parentLink) && i.DirIno != 0 && hexName(i.Base) &&
		(!i.Ready || i.Registering) &&
		filepath.Base(i.Stage) == i.Stage && strings.HasPrefix(i.Stage, ".stage-") &&
		i.AdminIno != 0 && filepath.Base(i.AdminStage) == i.AdminStage && strings.HasPrefix(i.AdminStage, ".admin-") &&
		(i.Release == nil || hexName(i.Release.Tip) && (i.Release.Admin == "" || i.Release.Admin == r.adminPath() &&
			i.Release.AdminFiles["gitdir"].Ino != 0))
}

func ensureProjectDir(dir string) error {
	made := os.Mkdir(dir, 0o700)
	if made != nil && !errors.Is(made, os.ErrExist) {
		return errProjectBoxUnsafe
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !physicalPath(dir) {
		return errProjectBoxUnsafe
	}
	if made == nil {
		return syncProjectDir(filepath.Dir(dir))
	}
	return nil
}

func (r projectRegistration) saveIntent(i projectBoxIntent, create bool) error {
	reg := r.registry()
	if !physicalPath(reg) || !r.validIntent(i) {
		return errProjectBoxUnsafe
	}
	tmp, err := os.CreateTemp(reg, ".intent-")
	if err != nil {
		return errProjectBoxUnsafe
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	encErr := json.NewEncoder(tmp).Encode(i)
	syncErr := tmp.Sync()
	if err := errors.Join(encErr, syncErr, tmp.Close()); err != nil {
		return errProjectBoxUnsafe
	}
	if create {
		err = os.Link(tmp.Name(), r.intentPath())
	} else {
		err = os.Rename(tmp.Name(), r.intentPath())
	}
	if err != nil {
		return errProjectBoxUnsafe
	}
	return syncProjectDir(reg)
}

func syncProjectDir(dir string) error {
	file, err := os.Open(dir) //nolint:gosec // the caller checked the physical directory of this Git registry
	if err != nil {
		return errProjectBoxUnsafe
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return errProjectBoxUnsafe
	}
	return nil
}

func (g *Git) reserveProjectDirectory(ctx context.Context, r projectRegistration) (projectBoxIntent, error) {
	var i projectBoxIntent
	if _, err := os.Lstat(r.path); !errors.Is(err, os.ErrNotExist) {
		return i, errProjectBoxUnsafe
	}
	if _, err := os.Lstat(r.adminPath()); !errors.Is(err, os.ErrNotExist) {
		return i, errProjectBoxUnsafe
	}
	if branch, proof, err := g.projectRefs(ctx, r); err != nil || branch != "" || proof != "" {
		return i, errProjectBoxUnsafe
	}
	if known, err := g.Registered(ctx, r.parentID.CommonDir, r.path); err != nil || known.Registered {
		return i, errProjectBoxUnsafe
	}
	base, err := g.projectHead(ctx, r.parent)
	if err != nil {
		return i, err
	}
	for _, dir := range []string{r.refsDir(), r.registry()} {
		if err := ensureProjectDir(dir); err != nil {
			return i, err
		}
	}
	stage, err := os.MkdirTemp(r.registry(), ".stage-")
	if err != nil {
		return i, errProjectBoxUnsafe
	}
	dev, ino, err := statDirID(stage)
	if err != nil {
		_ = os.Remove(stage)
		return i, errProjectBoxUnsafe
	}
	admin, err := os.MkdirTemp(r.registry(), ".admin-")
	if err != nil {
		_ = os.Remove(stage)
		return i, errProjectBoxUnsafe
	}
	adminDev, adminIno, err := statDirID(admin)
	if err != nil {
		_ = os.Remove(stage)
		_ = os.Remove(admin)
		return i, errProjectBoxUnsafe
	}
	i = projectBoxIntent{
		ParentGit: r.parentID.GitDir, ParentDev: r.parentID.DirDev, ParentIno: r.parentID.DirIno, ParentOp: r.parentID.Op,
		ParentLink: *r.parentLink, Stage: filepath.Base(stage), Base: base, DirDev: dev, DirIno: ino,
		AdminStage: filepath.Base(admin), AdminDev: adminDev, AdminIno: adminIno,
	}
	if err := r.saveIntent(i, true); err != nil {
		// A failed fsync leaves the receipt uncertain. Keep its known staging directory with it.
		return projectBoxIntent{}, err
	}
	return i, nil
}

func (g *Git) createProjectBox(ctx context.Context, r projectRegistration) error {
	i, err := r.intent()
	if errors.Is(err, workstate.ErrBoxMissing) {
		i, err = g.reserveProjectDirectory(ctx, r)
	}
	if err != nil || i.Release != nil || i.Ready {
		return errProjectBoxUnsafe
	}
	admin, err := r.projectAdminPresent(i)
	if err != nil {
		return err
	}
	known, err := g.Registered(ctx, r.parentID.CommonDir, r.path)
	if err != nil || known.Registered && (!admin || known.Admin != r.adminPath()) {
		return errProjectBoxUnsafe
	}
	if admin {
		return g.resumeProjectCheckout(ctx, r, i, r.adminPath())
	}
	if err := r.publishDirectory(i); err != nil {
		return err
	}
	branch, proof, err := g.projectRefs(ctx, r)
	if err != nil {
		return err
	}
	if branch == "" && proof == "" {
		// The branch and its ownership ref are either both ours or both absent, even if the answer is lost.
		input := fmt.Sprintf("create %s %s\ncreate %s %s\n", r.ref(), i.Base, r.proofRef(), i.Base)
		if err := g.updateProjectRefs(ctx, r, input); err != nil {
			return err
		}
	} else if branch != i.Base || proof != i.Base {
		return errProjectBoxUnsafe
	}
	// Publish the proven administrative directory without replacing anything. Git's backlink need not exist yet
	// for a retry to know which directory belongs to this intent.
	i.Registering = true
	if err := r.saveIntent(i, false); err != nil {
		return err
	}
	if err := r.publishProjectAdmin(i); err != nil {
		return err
	}
	return g.resumeProjectCheckout(ctx, r, i, r.adminPath())
}

func (r projectRegistration) projectAdminPresent(i projectBoxIntent) (bool, error) {
	path := r.adminPath()
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if !matchingDirectoryID(path, i.AdminDev, i.AdminIno) {
		return false, errProjectBoxUnsafe
	}
	return true, nil
}

func (r projectRegistration) publishProjectAdmin(i projectBoxIntent) error {
	stage, admin := r.adminStage(i), r.adminPath()
	if !physicalPath(filepath.Dir(admin)) || !matchingDirectoryID(stage, i.AdminDev, i.AdminIno) || !emptyProjectDir(stage) || moveProjectDirectory(stage, admin) != nil {
		return errProjectBoxUnsafe
	}
	return errors.Join(syncProjectDir(filepath.Dir(admin)), syncProjectDir(r.registry()))
}

func (r projectRegistration) publishDirectory(i projectBoxIntent) error {
	stage := filepath.Join(r.registry(), i.Stage)
	if _, err := os.Lstat(r.path); errors.Is(err, os.ErrNotExist) {
		if !matchingDirectory(stage, i) || !emptyProjectDir(stage) || moveProjectDirectory(stage, r.path) != nil {
			return errProjectBoxUnsafe
		}
		if err := errors.Join(syncProjectDir(filepath.Dir(r.path)), syncProjectDir(r.registry())); err != nil {
			return err
		}
	}
	if !matchingDirectory(r.path, i) || !emptyProjectDir(r.path) {
		return errProjectBoxUnsafe
	}
	return nil
}

func emptyProjectDir(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

func matchingDirectory(dir string, i projectBoxIntent) bool {
	return matchingDirectoryID(dir, i.DirDev, i.DirIno)
}

func matchingDirectoryID(dir string, dev, ino uint64) bool {
	if !physicalPath(dir) {
		return false
	}
	actualDev, actualIno, err := statDirID(dir)
	return err == nil && actualDev == dev && actualIno == ino
}

func (r projectRegistration) checkLock(admin string, i projectBoxIntent, unlocked bool) (bool, error) {
	file := filepath.Join(admin, "locked")
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) && unlocked {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > projectLockMax || !physicalPath(file) {
		return false, errProjectBoxUnsafe
	}
	raw, err := readSmall(file)
	if err != nil || strings.TrimSpace(raw) != r.mark(i) {
		return false, errProjectBoxUnsafe
	}
	return true, nil
}

func (g *Git) projectRefs(ctx context.Context, r projectRegistration) (branch, proof string, err error) {
	out, err := g.runCommon(ctx, r.parentID.CommonDir, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", r.ref(), r.proofRef())
	if err != nil {
		return "", "", err
	}
	for raw := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(raw)
		if len(fields) == 0 || (fields[0] != r.ref() && fields[0] != r.proofRef()) {
			continue
		}
		if len(fields) != 2 || !hexName(fields[1]) {
			return "", "", errProjectBoxUnsafe
		}
		if fields[0] == r.ref() {
			branch = fields[1]
		} else {
			proof = fields[1]
		}
	}
	return branch, proof, nil
}

func (g *Git) updateProjectRefs(ctx context.Context, r projectRegistration, commands string) error {
	args := append(append([]string{}, safeGitConfig...), "update-ref", "--no-deref", "--stdin")
	_, err := g.runInput(ctx, r.parentID.CommonDir, nil, strings.NewReader(commands), args...)
	return err
}
