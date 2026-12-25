package worklocalbroker

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckPeerRefusesForeignUID(t *testing.T) {
	if err := checkPeer(501, func() (uint32, error) { return 501, nil }); err != nil {
		t.Fatalf("own uid refused: %v", err)
	}
	if err := checkPeer(501, func() (uint32, error) { return 502, nil }); !errors.Is(err, errForeignPeer) {
		t.Fatalf("foreign uid: %v, want errForeignPeer", err)
	}
	readErr := errors.New("no credentials")
	if err := checkPeer(501, func() (uint32, error) { return 0, readErr }); !errors.Is(err, readErr) {
		t.Fatalf("unreadable peer: %v, want the read error", err)
	}
}

func TestPeerUIDOfSocketIsThisProcess(t *testing.T) {
	base := shortDir(t)
	path := filepath.Join(base, "peer.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	server := <-accepted
	t.Cleanup(func() { _ = server.Close() })
	uid, err := peerUIDOf(server)
	if err != nil {
		t.Fatal(err)
	}
	if uid != uint32(os.Getuid()) {
		t.Fatalf("peer uid = %d, want %d", uid, os.Getuid())
	}
}
