//go:build darwin || linux

package filechange

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestExchangePreservesFileMetadata(t *testing.T) {
	r := newRig(t)
	r.put(prices, oldPrices)
	path := filepath.Join(r.root, prices)
	key := "user.breans.filechange-test"
	if runtime.GOOS == "darwin" {
		key = "com.breans.filechange-test"
	}
	if err := unix.Setxattr(path, key, []byte("owner-label"), 0); err != nil {
		t.Fatal(err)
	}
	s := r.open()
	p := r.prepare(s, r.priceInput("прайс"))
	if p.Change.State != Applied {
		t.Fatalf("change=%+v", p)
	}
	buf := make([]byte, 64)
	n, err := unix.Getxattr(path, key, buf)
	if err != nil || string(buf[:max(n, 0)]) != "owner-label" {
		t.Fatalf("xattr=%q err=%v", buf[:max(n, 0)], err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode=%v err=%v", info, err)
	}
}
