package workapi

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// shortDir returns a private temporary directory with a short path: a Unix socket path is limited to
// about one hundred bytes, and the macOS temporary root is long.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "wcapi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// nopDeps returns use cases that are never reached by the listen tests.
func nopDeps() Deps {
	return Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}}
}

func TestCheckPeerAcceptsTheOwnerAndRefusesAnotherUID(t *testing.T) {
	if err := checkPeer(501, func() (uint32, error) { return 501, nil }); err != nil {
		t.Fatalf("owner refused: %v", err)
	}
	if err := checkPeer(501, func() (uint32, error) { return 502, nil }); !errors.Is(err, errForeignPeer) {
		t.Fatalf("foreign uid: %v", err)
	}
	if err := checkPeer(501, func() (uint32, error) { return 0, errors.New("no credentials") }); err == nil {
		t.Fatal("an unreadable peer was accepted")
	}
}

func TestListenRefusesALiveSocketAndKeepsIt(t *testing.T) {
	path := filepath.Join(shortDir(t), "workcore.sock")
	live, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Close() }()
	_, err = Listen(context.Background(), path, nopDeps(), time.Second)
	if !errors.Is(err, ErrSocketInUse) {
		t.Fatalf("live socket: %v", err)
	}
	if _, statErr := os.Lstat(path); statErr != nil {
		t.Fatalf("the live socket was removed: %v", statErr)
	}
}

func TestListenReplacesAStaleSocket(t *testing.T) {
	path := filepath.Join(shortDir(t), "workcore.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	srv, err := Listen(context.Background(), path, nopDeps(), time.Second)
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestListenNeverRemovesARegularFile(t *testing.T) {
	path := filepath.Join(shortDir(t), "workcore.sock")
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(context.Background(), path, nopDeps(), time.Second); !errors.Is(err, ErrNotSocket) {
		t.Fatalf("regular file: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the regular file was removed: %v", err)
	}
}

func TestListenRefusesAGroupReadableDirectory(t *testing.T) {
	sub := filepath.Join(shortDir(t), "open")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(context.Background(), filepath.Join(sub, "workcore.sock"), nopDeps(), time.Second); !errors.Is(err, ErrInsecureDir) {
		t.Fatalf("open directory: %v", err)
	}
}

func TestListenRequiresEveryUseCaseAndAPositiveTimeout(t *testing.T) {
	path := filepath.Join(shortDir(t), "workcore.sock")
	if _, err := Listen(context.Background(), path, Deps{}, time.Second); err == nil {
		t.Fatal("missing use cases were accepted")
	}
	if _, err := Listen(context.Background(), path, nopDeps(), 0); err == nil {
		t.Fatal("a zero timeout was accepted")
	}
}
