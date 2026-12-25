package worklocalbroker

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListenCreatesPrivateDirAndSocket(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, "run")
	ln, path, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	if path != filepath.Join(dir, socketName) {
		t.Fatalf("path = %q, want the socket inside the directory", path)
	}
	dinfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dinfo.Mode() != fs.ModeDir|0o700 {
		t.Fatalf("directory mode = %v, want drwx------", dinfo.Mode())
	}
	sinfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if sinfo.Mode().Type() != fs.ModeSocket || sinfo.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, want a socket with 0600", sinfo.Mode())
	}
}

func TestListenRefusesOpenDirectory(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Listen(dir); !errors.Is(err, ErrInsecureDir) {
		t.Fatalf("listen in a 0755 directory: %v, want ErrInsecureDir", err)
	}
}

func TestListenRefusesNonSocketPathAndKeepsIt(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, socketName)
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Listen(dir); !errors.Is(err, ErrNotSocket) {
		t.Fatalf("listen over a regular file: %v, want ErrNotSocket", err)
	}
	raw, err := os.ReadFile(file)
	if err != nil || string(raw) != "keep" {
		t.Fatalf("regular file was touched: %q %v", raw, err)
	}
}

func TestListenRefusesLiveSocket(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, "run")
	first, _, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if _, _, err := Listen(dir); !errors.Is(err, ErrSocketInUse) {
		t.Fatalf("second listen on a live socket: %v, want ErrSocketInUse", err)
	}
}

func TestListenReplacesStaleSocket(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale, err := net.Listen("unix", filepath.Join(dir, socketName))
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	ln, _, err := Listen(dir)
	if err != nil {
		t.Fatalf("listen over a stale socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
}

func TestListenRefusesLongPathBeforeTouchingDisk(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, strings.Repeat("d", 100))
	if _, _, err := Listen(dir); !errors.Is(err, ErrPathTooLong) {
		t.Fatalf("listen on a long path: %v, want ErrPathTooLong", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("directory was created for a refused path: %v", err)
	}
}
