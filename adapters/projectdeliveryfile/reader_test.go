package projectdeliveryfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectDeliveryFilesAreBoundedAndDoNotFollowLinks(t *testing.T) {
	data := t.TempDir()
	monitor := strings.Repeat("d", 64)
	name := monitor + ".receipt.json"
	outside := t.TempDir()
	dir := filepath.Join(data, "project-delivery")
	r := New(data)
	if err := os.WriteFile(filepath.Join(outside, name), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadProjectDeliveryReceipt(t.Context(), monitor); err == nil {
		t.Fatal("monitor directory symlink was followed")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, name), filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadProjectDeliveryReceipt(t.Context(), monitor); err == nil {
		t.Fatal("receipt symlink was followed")
	}
	if _, err := r.ReadProjectDeliveryConfig(t.Context(), "../"+monitor); err == nil {
		t.Fatal("unsafe name was accepted")
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), make([]byte, 8193), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadProjectDeliveryReceipt(t.Context(), monitor); err == nil {
		t.Fatal("oversized receipt was accepted")
	}
}
