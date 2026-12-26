// Package pagefiles serves a local page to the isolated browser for one look.
package pagefiles

import (
	"context"
	"crypto/rand"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
)

// Subdir pins a single directory without following a link, even when it changes during the open.
func Subdir(root *os.Root, name string) (*os.Root, error) {
	before, err := root.Lstat(name)
	if err != nil || !before.IsDir() {
		return nil, fs.ErrInvalid
	}
	sub, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if info, err := sub.Stat("."); err != nil || !os.SameFile(info, before) {
		_ = sub.Close()
		return nil, fs.ErrInvalid
	}
	return sub, nil
}

// pageFile opens regular files through the pinned directory, even if a path changes while it is being opened.
func pageFile(root *os.Root, name string, allowed func(string) bool) (*os.File, fs.FileInfo, error) {
	if !fs.ValidPath(name) || strings.Contains(name, "\\") {
		return nil, nil, fs.ErrInvalid
	}
	if allowed != nil {
		// Each Subdir has its own handle. Keep only the current directory and leave the caller's root open.
		original := root
		defer func() {
			if root != original {
				_ = root.Close()
			}
		}()
		for {
			part, rest, more := strings.Cut(name, "/")
			if !allowed(part) {
				return nil, nil, fs.ErrPermission
			}
			if !more {
				break
			}
			sub, err := Subdir(root, part)
			if err != nil {
				return nil, nil, err
			}
			if root != original {
				_ = root.Close()
			}
			root, name = sub, rest
		}
	}
	stat := root.Stat
	if allowed != nil {
		stat = root.Lstat
	}
	before, err := stat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, nil, fs.ErrInvalid
	}
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if allowed != nil {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := root.OpenFile(name, flags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, before) {
		_ = f.Close()
		return nil, nil, fs.ErrInvalid
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); allowed != nil && (!ok || stat.Nlink != 1) {
		_ = f.Close()
		return nil, nil, fs.ErrPermission
	}
	return f, info, nil
}

// Serve grants one unpredictable URL prefix for a single look, including relative assets.
// Serve checks every component and refuses links when the caller supplies a file policy.
func Serve(ctx context.Context, root *os.Root, name string, allowed func(string) bool) (pageURL string, closePage func(), err error) {
	f, _, err := pageFile(root, name, allowed)
	if err != nil {
		return "", nil, err
	}
	_ = f.Close()
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	prefix := "/" + rand.Text() + "/"
	address := url.URL{Scheme: "http", Host: l.Addr().String(), Path: prefix + name}
	s := &http.Server{ReadHeaderTimeout: 5 * time.Second, WriteTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, ok := strings.CutPrefix(r.URL.Path, prefix)
		if !ok || r.Host != address.Host || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			http.NotFound(w, r)
			return
		}
		body, info, err := pageFile(root, file, allowed)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer body.Close() //nolint:errcheck // read-only file
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, path.Base(file), info.ModTime(), body)
	})}
	go func() { _ = s.Serve(l) }()
	return address.String(), func() { _ = s.Close() }, nil
}
