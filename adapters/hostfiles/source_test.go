//go:build darwin || linux

package hostfiles

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func readAll(t *testing.T, f *os.File) string {
	t.Helper()
	defer f.Close() //nolint:errcheck // test
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOpenSourceReadsARegularFileInsideTheRoot(t *testing.T) {
	base := tempRoot(t)
	write(t, filepath.Join(base, "a", "b", "c.txt"), "inside")
	root := openRoot(t, base)
	f, err := root.OpenSource("a/b/c.txt", Filter{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, f); got != "inside" {
		t.Fatalf("got %q", got)
	}
}

func TestOpenSourceAppliesTheFilterToBothRoots(t *testing.T) {
	filter := Filter{Names: []string{"Private"}}
	for _, which := range []string{"work folder", "session"} {
		base := tempRoot(t)
		for _, p := range []string{".git/config", "sub/.ENV", "sub/Private/x.txt", "deep/id_rsa", "a/Credentials.json", "k.pem", "ok.txt"} {
			write(t, filepath.Join(base, p), "data")
		}
		root := openRoot(t, base)
		for _, p := range []string{".git/config", "sub/.ENV", "sub/Private/x.txt", "deep/id_rsa", "a/Credentials.json", "K.PEM", "SUB/.env"} {
			if _, err := root.OpenSource(p, filter, 100); !errors.Is(err, ErrRefusedName) {
				t.Errorf("%s: %q: got %v", which, p, err)
			}
		}
		f, err := root.OpenSource("ok.txt", filter, 100)
		if err != nil {
			t.Fatalf("%s: %v", which, err)
		}
		_ = f.Close()
	}
}

func TestOpenSourceRefusesPathsOutsideTheRoot(t *testing.T) {
	base := tempRoot(t)
	root := openRoot(t, base)
	for _, p := range []string{"/etc/hosts", "../x", "a/../../x", "", ".."} {
		if _, err := root.OpenSource(p, Filter{}, 100); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("%q: got %v", p, err)
		}
	}
}

func TestOpenSourceNeverFollowsASymlink(t *testing.T) {
	base := tempRoot(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "secret.txt"), "OUTSIDE")
	write(t, filepath.Join(base, "real", "f.txt"), "inside")
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(base, "link.txt"))
	mustSymlink(t, outside, filepath.Join(base, "dirlink"))
	mustSymlink(t, "real", filepath.Join(base, "rel"))
	root := openRoot(t, base)
	for _, p := range []string{"link.txt", "dirlink/secret.txt", "rel/f.txt", "real/../link.txt"} {
		f, err := root.OpenSource(p, Filter{}, 100)
		if err == nil {
			t.Errorf("%q: opened %q", p, readAll(t, f))
			continue
		}
		if !errors.Is(err, ErrSymlinkInPath) && !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("%q: got %v", p, err)
		}
	}
}

func TestOpenSourceSwapBeforeTheCallIsRefused(t *testing.T) {
	base := tempRoot(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "f.txt"), "OUTSIDE")
	write(t, filepath.Join(base, "sub", "f.txt"), "inside")
	root := openRoot(t, base)
	if err := os.Rename(filepath.Join(base, "sub"), filepath.Join(base, "sub.moved")); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, outside, filepath.Join(base, "sub"))
	if _, err := root.OpenSource("sub/f.txt", Filter{}, 100); !errors.Is(err, ErrSymlinkInPath) {
		t.Fatalf("got %v", err)
	}
}

// A component swapped for a symlink AFTER its descriptor was opened cannot redirect the walk: the next openat is relative
// to the descriptor already held, which still is the original directory.
func TestOpenSourceSwapDuringTheWalkCannotRedirectIt(t *testing.T) {
	base := tempRoot(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "f.txt"), "OUTSIDE")
	write(t, filepath.Join(base, "sub", "f.txt"), "inside")
	root := openRoot(t, base)
	root.hook = func(step string) {
		if step != "component:sub" {
			return
		}
		if err := os.Rename(filepath.Join(base, "sub"), filepath.Join(base, "sub.moved")); err != nil {
			t.Error(err)
			return
		}
		mustSymlink(t, outside, filepath.Join(base, "sub"))
	}
	f, err := root.OpenSource("sub/f.txt", Filter{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, f); got != "inside" {
		t.Fatalf("the walk was redirected: read %q", got)
	}
}

// The final file swapped for a symlink between the opening of its directory and the opening of the file is refused.
func TestOpenSourceSwapOfTheFinalFileIsRefused(t *testing.T) {
	base := tempRoot(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "secret.txt"), "OUTSIDE")
	write(t, filepath.Join(base, "sub", "f.txt"), "inside")
	root := openRoot(t, base)
	root.hook = func(step string) {
		if step != "component:sub" {
			return
		}
		p := filepath.Join(base, "sub", "f.txt")
		_ = os.Remove(p)
		mustSymlink(t, filepath.Join(outside, "secret.txt"), p)
	}
	f, err := root.OpenSource("sub/f.txt", Filter{}, 100)
	if err == nil {
		t.Fatalf("read %q", readAll(t, f))
	}
	if !errors.Is(err, ErrSymlinkInPath) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenSourceChecksTheOpenDescriptor(t *testing.T) {
	base := tempRoot(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "secret.txt"), "OUTSIDE")
	write(t, filepath.Join(base, "big.txt"), "0123456789")
	if err := os.Link(filepath.Join(outside, "secret.txt"), filepath.Join(base, "hard.txt")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(base, "adir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(base, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := openRoot(t, base)
	cases := []struct {
		path string
		want error
	}{
		{"hard.txt", ErrNotRegularFile},
		{"adir", ErrNotRegularFile},
		{"pipe", ErrNotRegularFile},
		{"big.txt/x", ErrNotRegularFile},
		{"big.txt", ErrTooLarge},
		{"missing.txt", ErrNotFound},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, c := range cases {
			if _, err := root.OpenSource(c.path, Filter{}, 5); !errors.Is(err, c.want) {
				t.Errorf("%q: got %v, want %v", c.path, err, c.want)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO held the open")
	}
}

func TestOpenRootRefusesASymlinkAndAFile(t *testing.T) {
	base := tempRoot(t)
	write(t, filepath.Join(base, "f"), "x")
	mustSymlink(t, base, filepath.Join(base, "link"))
	if _, err := OpenRoot(filepath.Join(base, "link")); !errors.Is(err, ErrSymlinkInPath) {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := OpenRoot(filepath.Join(base, "f")); !errors.Is(err, ErrNotRegularFile) {
		t.Fatalf("file: %v", err)
	}
	if _, err := OpenRoot(filepath.Join(base, "nope")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if strings.TrimSpace(base) == "" {
		t.Fatal()
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// HF-9.

func TestOpenSourceClassifiesABadMiddleComponentWithAStableReason(t *testing.T) {
	base := tempRoot(t)
	outside := tempRoot(t)
	write(t, filepath.Join(base, "a", "b"), "b is a regular file")
	write(t, filepath.Join(outside, "file"), "OUTSIDE")
	mustSymlink(t, outside, filepath.Join(base, "a", "link"))
	root := openRoot(t, base)
	for path, want := range map[string]error{
		"a/b/file":    ErrNotRegularFile,
		"a/link/file": ErrSymlinkInPath,
		"a/none/file": ErrNotFound,
	} {
		_, err := root.OpenSource(path, Filter{}, 100)
		if !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", path, err, want)
		}
		if _, ok := errors.AsType[*Error](err); !ok {
			t.Errorf("%q: not a typed refusal: %v", path, err)
		}
	}
}
