package personalupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// ErrDesktopBusy reports that another trusted process is using the local GUI.
var ErrDesktopBusy = errors.New("desktop_busy")

// ErrDesktopLease reports that a trusted GUI lease could not be established.
var ErrDesktopLease = errors.New("desktop_lease_unavailable")

// DesktopLeaseFD is the reserved descriptor of a lease passed to a trusted child.
const DesktopLeaseFD = 3

type desktopLeaseKey struct{}

// DesktopLeaseFrom returns the file to pass only to a trusted GUI subprocess via ExtraFiles.
func DesktopLeaseFrom(ctx context.Context) *os.File {
	file, _ := ctx.Value(desktopLeaseKey{}).(*os.File)
	return file
}

// OpenDesktopLease serializes GUI operations per OS user across installations and processes.
// Closing only this descriptor preserves the lease while a trusted inheriting process is alive.
func OpenDesktopLease(ctx context.Context, inherited bool) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	uid := os.Geteuid()
	path := "/tmp/breans-desktop-" + strconv.Itoa(uid)
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return ctx, nil, ErrDesktopLease
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || !ownedDesktopLease(info, uid, 0o700) {
		return ctx, nil, ErrDesktopLease
	}
	file, err := openDesktopLeaseFile(filepath.Join(path, "gui.lock"), uid, inherited)
	if err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, desktopLeaseKey{}, file), func() { _ = file.Close() }, nil
}

func ownedDesktopLease(info os.FileInfo, uid int, perms os.FileMode) bool {
	meta, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(meta.Uid) == uid && info.Mode().Perm() == perms
}

func openDesktopLeaseFile(path string, uid int, inherited bool) (*os.File, error) {
	probe, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600) //nolint:gosec // private uid-owned directory and fixed lease filename
	if err != nil {
		return nil, ErrDesktopLease
	}
	stat, err := probe.Stat()
	if err != nil || !stat.Mode().IsRegular() || !ownedDesktopLease(stat, uid, 0o600) {
		_ = probe.Close()
		return nil, ErrDesktopLease
	}
	locked := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if !inherited && locked == nil {
		return probe, nil
	}
	_ = probe.Close()
	if !errors.Is(locked, syscall.EWOULDBLOCK) {
		return nil, ErrDesktopLease
	}
	if !inherited {
		return nil, ErrDesktopBusy
	}
	// Verify that the inherited description names the locked inode and can hold
	// the lease without a gap or an overlapping holder.
	file := os.NewFile(DesktopLeaseFD, "inherited GUI lease")
	if file == nil {
		return nil, ErrDesktopLease
	}
	fd := int(file.Fd())
	syscall.CloseOnExec(fd)
	got, err := file.Stat()
	if err != nil || !os.SameFile(stat, got) || syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = file.Close()
		return nil, ErrDesktopLease
	}
	return file, nil
}
