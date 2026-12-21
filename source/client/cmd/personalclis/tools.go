package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

func runTools(check string, out io.Writer) error {
	if check != "" {
		f, err := os.Open(check) //nolint:gosec // explicit operator build input
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		raw, err := io.ReadAll(io.LimitReader(f, personalupdate.MaxToolsManifestBytes+1))
		if err != nil {
			return err
		}
		_, err = personalupdate.ParseToolsManifest(raw)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 15 * time.Minute, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("registry redirects are refused") }}
	meta, err := metadata(ctx, client, clisupport.DesktopTool, clisupport.DesktopVersion)
	if err != nil {
		return err
	}
	if err := personalupdate.RegistryURL(meta.Dist.Tarball); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, meta.Dist.Tarball, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("npm tools: status %d", resp.StatusCode)
	}
	f, err := os.CreateTemp("", "personal-tools-*.tgz")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	defer func() { _ = os.Remove(f.Name()) }()
	n, err := io.Copy(f, io.LimitReader(resp.Body, personalupdate.MaxToolsTarballBytes+1))
	if err != nil {
		return err
	}
	if n > personalupdate.MaxToolsTarballBytes {
		return errors.New("desktop archive exceeds limit")
	}
	m, err := personalupdate.DiscoverDesktop(ctx, f, meta.Dist.Integrity, meta.Dist.Tarball)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if _, err := personalupdate.ParseToolsManifest(raw); err != nil {
		return err
	}
	_, err = out.Write(append(raw, '\n'))
	return err
}
