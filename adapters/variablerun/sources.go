//go:build linux || darwin

package variablerun

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func prepare(ctx context.Context, root, dir string) error {
	for _, part := range []string{"work", "home", "tmp"} {
		if err := os.Mkdir(filepath.Join(root, part), 0o700); err != nil {
			return err
		}
	}
	if dir == "" {
		return nil
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return errRefused
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errRefused
	}
	src, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	budget := copyBudget{bytes: 16 << 20, entries: 1024}
	return budget.copy(ctx, src, info, filepath.Join(root, "work"), 0)
}

type copyBudget struct {
	entries int
	bytes   int64
}

func (b *copyBudget) copy(ctx context.Context, src *os.Root, info os.FileInfo, dest string, depth int) error {
	actual, err := src.Stat(".")
	if err != nil || !os.SameFile(info, actual) || depth > 16 {
		return errRefused
	}
	d, err := src.Open(".")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(b.entries + 1)
	_ = d.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(names) > b.entries {
		return errRefused
	}
	b.entries -= len(names)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		lower := strings.ToLower(name)
		if strings.HasPrefix(name, ".") || lower == "auth.json" || strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".key") {
			continue
		}
		path := filepath.Join(dest, name)
		entry, err := src.Lstat(name)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			sub, err := src.OpenRoot(name)
			if err != nil {
				return err
			}
			err = os.Mkdir(path, 0o700)
			if err == nil {
				err = b.copy(ctx, sub, entry, path, depth+1)
			}
			_ = sub.Close()
			if err != nil {
				return err
			}
			continue
		}
		if err := b.file(src, name, entry, path); err != nil {
			return err
		}
	}
	return nil
}

// Check link count on the actual descriptor. A directory entry can have
// changed between listing and opening, including into a FIFO or a hard link.
func (b *copyBudget) file(src *os.Root, name string, entry os.FileInfo, path string) error {
	if !entry.Mode().IsRegular() || entry.Size() > b.bytes {
		return errRefused
	}
	f, err := src.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, entry) || !info.Mode().IsRegular() {
		return errRefused
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 {
		return errRefused
	}
	data, err := io.ReadAll(io.LimitReader(f, b.bytes+1))
	if err != nil || int64(len(data)) > b.bytes {
		return errRefused
	}
	b.bytes -= int64(len(data))
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // exclusive creation in the private copy
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if _, err := out.Write(data); err != nil {
		return err
	}
	if info.Mode()&0o111 != 0 {
		return out.Chmod(0o700)
	}
	return nil
}
