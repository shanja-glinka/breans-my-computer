package personalupdate

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Extraction bounds cover the native packages without permitting an unbounded compressed stream or archive listing.
const (
	maxCLIBinary  = 512 << 20
	maxCLIArchive = 1 << 30
	maxCLIEntries = 4096
)

func extractCLI(ctx context.Context, src io.Reader, bin, member string) error {
	found := false
	err := walkCLIArchive(ctx, src, func(h *tar.Header, r io.Reader) error {
		if strings.TrimSuffix(h.Name, "/") != member {
			return nil
		}
		if found || h.Typeflag != tar.TypeReg || h.Size <= 0 {
			return errCLIArchive
		}
		if _, err := writeCLIFile(r, bin, h.Size, true); err != nil {
			return err
		}
		found = true
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		return errCLIArchive
	}
	return nil
}

// walkCLIArchive applies the same path, type, duplicate and expansion bounds to discovery and both install layouts.
func walkCLIArchive(ctx context.Context, src io.Reader, visit func(*tar.Header, io.Reader) error) error {
	z, err := gzip.NewReader(src)
	if err != nil {
		return fmt.Errorf("%w: %w", errCLIArchive, err)
	}
	defer func() { _ = z.Close() }()
	limited := &io.LimitedReader{R: z, N: maxCLIArchive + 1}
	r := tar.NewReader(limited)
	seen := map[string]bool{}
	var declared int64
	for count := 0; ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || count >= maxCLIEntries || limited.N <= 0 {
			return errCLIArchive
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !safeCLIMember(name) || len(name) > 256 || seen[name] ||
			(h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir) || h.Linkname != "" ||
			h.Size < 0 || h.Size > maxCLIBinary || (h.Typeflag == tar.TypeDir && h.Size != 0) {
			return errCLIArchive
		}
		seen[name] = true
		declared += h.Size
		if declared > maxCLIArchive {
			return errCLIArchive
		}
		if err := visit(h, r); err != nil {
			return err
		}
	}
	// Drain the gzip trailer too: CRC failures and bytes beyond the archive cap refuse the whole install.
	if _, err := io.Copy(io.Discard, limited); err != nil || limited.N <= 0 {
		return errCLIArchive
	}
	return nil
}
