package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDigestCacheKeepsOnlyWhatRootAloneCanChange: the digest of a system file is read once, and the file of an ordinary user at every call.
func TestDigestCacheKeepsOnlyWhatRootAloneCanChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can change every file")
	}
	system, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	fresh := &digestCache{now: func() time.Time { return time.Time{} }}
	if _, err := fresh.of(system); err != nil || len(fresh.digests) != 0 {
		t.Fatalf("a file that has just changed is kept: %v, %v", fresh.digests, err)
	}
	c := &digestCache{}
	want, err := fileDigest(system)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.of(system); err != nil || got != want {
		t.Fatalf("digest = %q, %v; want %q", got, err, want)
	}
	kept, ok := c.digests[system]
	if !ok {
		t.Fatalf("the digest of %s is not kept", system)
	}
	// A kept digest is answered without reading; another identity of the file is read again.
	c.digests[system] = keptDigest{identity: kept.identity, digest: "sha256:kept"}
	if got, _ := c.of(system); got != "sha256:kept" {
		t.Fatalf("the file was read again: %q", got)
	}
	c.digests[system] = keptDigest{identity: "another", digest: "sha256:kept"}
	if got, _ := c.of(system); got != want {
		t.Fatalf("a changed file kept its digest: %q", got)
	}
	own := filepath.Join(t.TempDir(), "cli")
	for _, text := range []string{"one", "two"} {
		if err := os.WriteFile(own, []byte(text), 0o700); err != nil { //nolint:gosec // a stand-in executable
			t.Fatal(err)
		}
		want, err := fileDigest(own)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := c.of(own); err != nil || got != want {
			t.Fatalf("digest of an own file = %q, %v; want %q", got, err, want)
		}
	}
	if len(c.digests) != 1 {
		t.Fatalf("a file of an ordinary user is kept: %v", c.digests)
	}
}
