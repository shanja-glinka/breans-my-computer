package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// cmdVerifyManifest checks the exact metadata copied to the private staging
// directory by pack-release. There is no signing key or executable from the
// feed in this step. The archiver checks the payload as it streams each file.
func cmdVerifyManifest(args []string, out io.Writer) error {
	fs := newFlags("verify-manifest")
	dir := fs.String("package", "", "staged public metadata directory")
	trust := fs.String("trust", "", "independently trusted public release key list")
	release := fs.String("release", "", "expected release label")
	serial := fs.Uint64("serial", 0, "expected release serial")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *dir == "" || *trust == "" || *release == "" || *serial == 0 {
		return errors.New("verify-manifest needs --package, --trust, --release and a positive --serial")
	}
	anchors, err := loadTrust(*trust)
	if err != nil {
		return err
	}
	ctx := context.Background()
	src := personalupdate.DirSource{Dir: *dir}
	trusted, chain, err := personalupdate.Trust(ctx, src, anchors)
	if err != nil {
		return err
	}
	// Walk also accepts already-known transitions from a local history.
	// An archive must contain only fresh transitions verified in this walk.
	top := 0
	for _, anchor := range anchors {
		top = max(top, anchor.N)
	}
	for i, link := range chain {
		transition, err := personalrelease.ParseTransition(link.Raw)
		if err != nil {
			return err
		}
		if transition.N != top+i+1 {
			return fmt.Errorf("key transition %d does not match expected index %d", transition.N, top+i+1)
		}
	}
	// A gap or a prefix below the supplied anchors would otherwise put
	// unchecked transition bytes into the archive. Use the anchor immediately
	// preceding the first included transition for a historical chain.
	entries, err := os.ReadDir(filepath.Join(*dir, "keys"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) != 2*len(chain) {
		return errors.New("unverified release key transitions: check the chain and the initial trust list")
	}
	m, raw, _, err := personalupdate.Manifest(ctx, src, trusted)
	if err != nil {
		return err
	}
	if m.Release != *release || m.Serial != *serial {
		return fmt.Errorf("signed release %s serial %d does not match expected %s serial %d", m.Release, m.Serial, *release, *serial)
	}
	return json.NewEncoder(out).Encode(struct {
		Release string `json:"release"`
		Serial  uint64 `json:"serial,string"`
		SHA256  string `json:"manifestSha256"`
	}{m.Release, m.Serial, fmt.Sprintf("%x", sha256.Sum256(raw))})
}
