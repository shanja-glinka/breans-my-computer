package main

import (
	"context"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

// runArchives validates the CLI list at check and saves its archives into dir (the -archives flag of the command).
func runArchives(check string, tools bool, dir, platform string) error {
	if check == "" || tools {
		return errors.New("-archives needs -check <CLI list> and is not for -tools")
	}
	if err := run(context.Background(), check, io.Discard); err != nil {
		return err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // DefaultTransport is the standard HTTP transport
	transport.ResponseHeaderTimeout = 30 * time.Second
	client := &http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return errors.New("npm registry redirects are refused")
	}}
	return saveArchives(context.Background(), client, check, dir, platform, os.Stderr)
}

// archiveTimeout bounds the download of one archive.
const archiveTimeout = 30 * time.Minute

// saveArchives makes sure that dir holds the archive of every package of the CLI list at path, each as <SHA-512 in hex>.tgz
// (personalupdate.CLIMirrorFile): the files the archive mirror of the product server serves (D-180). platform limits the packages to
// one "<os>-<arch>" of the list ("" or "all" is every one). A file already there whose digest matches stays; a missing or damaged one
// is downloaded from the registry, checked against the SHA-512 of the list and moved into place only when it matches, so a break
// leaves no half file under its final name. Nothing else in dir is touched.
func saveArchives(ctx context.Context, client *http.Client, path, dir, platform string, log io.Writer) error {
	raw, err := os.ReadFile(path) //nolint:gosec // explicit build input supplied by the operator
	if err != nil {
		return err
	}
	if len(raw) > personalupdate.MaxCLIManifestBytes {
		return errors.New("the CLI list is too large")
	}
	if _, err := personalupdate.ParseCLIManifest(raw); err != nil {
		return err
	}
	var list personalupdate.CLIManifest
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	type archive struct{ file, url, integrity string }
	want := map[string]archive{}
	for _, spec := range list.CLI {
		for name, target := range spec.Targets {
			if platform != "" && platform != "all" && name != platform {
				continue
			}
			file, err := personalupdate.CLIMirrorFile(target.Integrity)
			if err != nil {
				return err
			}
			want[file] = archive{file: file, url: target.Tarball, integrity: target.Integrity}
		}
	}
	if len(want) == 0 {
		return fmt.Errorf("the CLI list has no package for the platform %q", platform)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a public directory of the web server
		return err
	}
	files := make([]string, 0, len(want))
	for file := range want {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		a := want[file]
		final := filepath.Join(dir, a.file)
		if ok, err := archiveMatches(final, strings.TrimSuffix(a.file, ".tgz")); err != nil {
			return err
		} else if ok {
			_, _ = fmt.Fprintf(log, "personalclis: archive %s is in place\n", a.file[:12])
			continue
		}
		_, _ = fmt.Fprintf(log, "personalclis: downloading archive %s\n", a.file[:12])
		if err := downloadArchive(ctx, client, a.url, final, strings.TrimSuffix(a.file, ".tgz")); err != nil {
			return fmt.Errorf("archive %s: %w", a.file[:12], err)
		}
	}
	return nil
}

// archiveMatches reports whether the file exists and its SHA-512 is wantHex; a missing file is false, not an error.
func archiveMatches(path, wantHex string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // a file of the archive directory chosen by the operator
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	h := sha512.New()
	if _, err := io.Copy(h, io.LimitReader(f, personalupdate.MaxCLITarballBytes+1)); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == wantHex, nil
}

// downloadArchive fetches one registry archive into a temporary file next to final, checks its SHA-512 and renames it.
func downloadArchive(ctx context.Context, client *http.Client, raw, final, wantHex string) error {
	if err := personalupdate.RegistryURL(raw); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, archiveTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("npm tarball: status %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(final), ".archive-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha512.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, personalupdate.MaxCLITarballBytes+1))
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if n > personalupdate.MaxCLITarballBytes {
		_ = tmp.Close()
		return errors.New("npm tarball exceeds the limit")
	}
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(h.Sum(nil))), []byte(wantHex)) != 1 {
		_ = tmp.Close()
		return errors.New("the SHA-512 of the downloaded archive does not match the CLI list")
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), final)
}
