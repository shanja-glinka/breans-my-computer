// Command personalclis resolves the native npm CLI packages into the unsigned CLI payload of a personal release: for each
// CLI the newest stable version inside its supported range (clisupport, D-172), with the SHA-512 of every platform
// package. The choice is made here, at build time, and the hashes go into the signed list; a user's machine never
// resolves a version. Run it on a networked build host before build.sh; -check validates an existing payload without
// network access.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

func main() {
	check := flag.String("check", "", "validate this CLI payload without network access")
	tools := flag.Bool("tools", false, "resolve or validate the separate desktop tools payload")
	archives := flag.String("archives", "", "with -check: also save the registry archives of the list into this directory as <sha512 hex>.tgz, the files of the archive mirror (D-180); an archive already there is kept")
	platform := flag.String("platform", "all", "with -archives: save only the packages of this <os>-<arch> of the list (default all)")
	fetchTimeout := flag.Duration("fetch-timeout", defaultFetchTimeout, "bound of one CLI archive download while the CLI list is resolved (not -tools or -archives); raise it on a slow network")
	flag.Parse()
	var err error
	switch {
	case *archives != "":
		err = runArchives(*check, *tools, *archives, *platform)
	case *tools:
		err = runTools(*check, os.Stdout)
	default:
		err = run(withFetchTimeout(context.Background(), *fetchTimeout), *check, os.Stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "personalclis:", err)
		os.Exit(1)
	}
}

// defaultFetchTimeout bounds one npm archive download unless -fetch-timeout says otherwise.
const defaultFetchTimeout = 15 * time.Minute

// resolutionWindows is how many archive windows a whole CLI resolution may take: the four archives of the one complete candidate,
// three attempts each, plus one.
const resolutionWindows = 13

// resolutionOverhead is the time a resolution keeps beside its archive windows for the registry metadata reads (two minutes each, two
// executors and up to five candidates of five reads) and the pauses between download attempts.
const resolutionOverhead = 30 * time.Minute

// fetchTimeoutKey carries the bound of one archive download in the context of a resolution.
type fetchTimeoutKey struct{}

// withFetchTimeout records d (when positive) as the bound of each archive download under ctx.
func withFetchTimeout(ctx context.Context, d time.Duration) context.Context {
	if d <= 0 {
		return ctx
	}
	return context.WithValue(ctx, fetchTimeoutKey{}, d)
}

// fetchTimeoutOf is the bound of one archive download under ctx: the recorded one, or the default.
func fetchTimeoutOf(ctx context.Context) time.Duration {
	if d, ok := ctx.Value(fetchTimeoutKey{}).(time.Duration); ok && d > 0 {
		return d
	}
	return defaultFetchTimeout
}

func run(parent context.Context, check string, out io.Writer) error {
	if check != "" {
		f, err := os.Open(check) //nolint:gosec // explicit build input supplied by the operator
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		raw, err := io.ReadAll(io.LimitReader(f, personalupdate.MaxCLIManifestBytes+1))
		if err != nil {
			return err
		}
		_, err = personalupdate.ParseCLIManifest(raw)
		return err
	}
	// The whole resolution keeps at least an hour and room for every attempt the list allows at the chosen per-archive bound: only a
	// complete candidate downloads (resolveVersion checks every target first), four archives of three attempts each, and one window of slack.
	ctx, cancel := context.WithTimeout(parent, max(time.Hour, resolutionWindows*fetchTimeoutOf(parent)+resolutionOverhead))
	defer cancel()
	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // DefaultTransport is the standard HTTP transport
	transport.ResponseHeaderTimeout = 30 * time.Second
	client := &http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return errors.New("npm registry redirects are refused")
	}}
	m, err := resolve(ctx, client)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if _, err := personalupdate.ParseCLIManifest(raw); err != nil {
		return err
	}
	_, err = out.Write(append(raw, '\n'))
	return err
}

type npmMetadata struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Dist                 struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

func metadata(ctx context.Context, client *http.Client, pkg, version string) (npmMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var m npmMetadata
	raw := "https://registry.npmjs.org/" + url.PathEscape(pkg) + "/" + url.PathEscape(version)
	// Escaped scoped package names are intentional for registry metadata, not tarball URLs.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, http.NoBody)
	if err != nil {
		return m, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return m, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return m, fmt.Errorf("npm %s@%s: status %d", pkg, version, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return m, errors.New("npm metadata exceeds limit or could not be read")
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	if m.Name != pkg || m.Version != version {
		return m, fmt.Errorf("npm metadata identity differs: %s@%s", pkg, version)
	}
	return m, nil
}

// maxPackument bounds the registry's version list of one package; Codex lists a version per platform too.
const maxPackument = 64 << 20

// maxCandidates is how many of the newest versions of the range are tried when the newest has no native packages yet.
const maxCandidates = 5

// errNoNative marks a version whose native package of a platform is not published (yet): the next older one is tried.
var errNoNative = errors.New("npm native package is not published")

// packageVersions lists the versions of pkg without deprecated ones, from the registry's abbreviated package document.
func packageVersions(ctx context.Context, client *http.Client, pkg string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.npmjs.org/"+url.PathEscape(pkg), http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.npm.install-v1+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("npm %s: status %d", pkg, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPackument+1))
	if err != nil || len(data) > maxPackument {
		return nil, errors.New("npm version list exceeds limit or could not be read")
	}
	var doc struct {
		Name     string `json:"name"`
		Versions map[string]struct {
			Deprecated string `json:"deprecated"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Name != pkg {
		return nil, fmt.Errorf("npm version list identity differs: %s", pkg)
	}
	versions := make([]string, 0, len(doc.Versions))
	for v, info := range doc.Versions {
		if info.Deprecated == "" {
			versions = append(versions, v)
		}
	}
	return versions, nil
}

func resolve(ctx context.Context, client *http.Client) (personalupdate.CLIManifest, error) {
	m := personalupdate.CLIManifest{Schema: 1, CLI: map[string]personalupdate.CLISpec{}}
	for _, executor := range []string{clisupport.Claude, clisupport.Codex} {
		pkg := "@openai/codex"
		if executor == clisupport.Claude {
			pkg = "@anthropic-ai/claude-code"
		}
		versions, err := packageVersions(ctx, client, pkg)
		if err != nil {
			return m, err
		}
		spec := clisupport.RangeOf(executor).Spec()
		candidates := clisupport.Candidates(executor, versions)
		if len(candidates) == 0 {
			return m, fmt.Errorf("npm %s has no stable version in %s", pkg, spec)
		}
		candidates = candidates[:min(len(candidates), maxCandidates)]
		for i, version := range candidates {
			resolved, err := resolveVersion(ctx, client, executor, pkg, version)
			if errors.Is(err, errNoNative) && i+1 < len(candidates) {
				_, _ = fmt.Fprintf(os.Stderr, "personalclis: %s %s is not complete yet (%v), trying the next one\n", executor, version, err)
				continue
			}
			if err != nil {
				return m, err
			}
			_, _ = fmt.Fprintf(os.Stderr, "personalclis: %s %s (newest stable in %s)\n", executor, version, spec)
			m.CLI[executor] = resolved
			break
		}
	}
	return m, nil
}

// resolveVersion resolves the native packages of one exact version of an executor, with the integrity of each. Every target's native
// package is looked up first, so an incomplete version is refused before any archive is downloaded (review F1B-33); only a complete one
// downloads its Codex archives.
func resolveVersion(ctx context.Context, client *http.Client, executor, pkg, version string) (personalupdate.CLISpec, error) {
	spec := personalupdate.CLISpec{Version: version, Targets: map[string]personalupdate.CLITarget{}}
	parent, err := metadata(ctx, client, pkg, version)
	if err != nil {
		return spec, err
	}
	type native struct {
		target, pkg, version, tarball, integrity string
	}
	natives := make([]native, 0, 4)
	for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"} {
		npmTarget := strings.ReplaceAll(target, "amd64", "x64")
		dependency := pkg + "-" + npmTarget
		ref := parent.OptionalDependencies[dependency]
		if ref == "" {
			return spec, fmt.Errorf("%w: %s@%s", errNoNative, dependency, version)
		}
		depPkg, depVersion, err := dependencyRef(dependency, ref)
		if err != nil {
			return spec, err
		}
		meta, err := metadata(ctx, client, depPkg, depVersion)
		if err != nil {
			return spec, err
		}
		natives = append(natives, native{target: target, pkg: depPkg, version: depVersion, tarball: meta.Dist.Tarball, integrity: meta.Dist.Integrity})
	}
	for _, n := range natives {
		bin := "package/claude"
		if executor == clisupport.Codex {
			bin, err = discoverBinRetry(ctx, client, n.tarball, n.integrity)
			if err != nil {
				return spec, fmt.Errorf("npm %s@%s: %w", n.pkg, n.version, err)
			}
		}
		spec.Targets[n.target] = personalupdate.CLITarget{
			Package: n.pkg, Version: n.version,
			Tarball: n.tarball, Integrity: n.integrity, Bin: bin,
		}
	}
	return spec, nil
}

// discoverBinAttempts is how many times a native archive is downloaded before the failure is reported: a dropped
// connection on a ~100 MB archive is common and the result does not depend on which attempt succeeds.
const discoverBinAttempts = 3

// discoverBinRetry runs discoverBin and repeats it after a pause on a failure while the context lives.
func discoverBinRetry(ctx context.Context, client *http.Client, raw, integrity string) (bin string, err error) {
	for attempt := 1; attempt <= discoverBinAttempts; attempt++ {
		bin, err = discoverBin(ctx, client, raw, integrity)
		if err == nil || ctx.Err() != nil || attempt == discoverBinAttempts {
			return bin, err
		}
		_, _ = fmt.Fprintf(os.Stderr, "personalclis: attempt %d of %d failed (%v), retrying\n", attempt, discoverBinAttempts, err)
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(time.Duration(attempt) * 3 * time.Second):
		}
	}
	return bin, err
}

// discoverBin downloads a bounded native package, verifies its SHA-512 and inspects its actual layout without execution.
func discoverBin(ctx context.Context, client *http.Client, raw, integrity string) (string, error) {
	if err := personalupdate.RegistryURL(raw); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeoutOf(ctx))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, http.NoBody)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("npm tarball: status %d", resp.StatusCode)
	}
	f, err := os.CreateTemp("", "personal-cli-inspect-*.tgz")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	defer func() { _ = os.Remove(f.Name()) }()
	n, err := io.Copy(f, io.LimitReader(resp.Body, personalupdate.MaxCLITarballBytes+1))
	if err != nil || n > personalupdate.MaxCLITarballBytes {
		return "", errors.New("npm tarball exceeds limit or could not be read")
	}
	return personalupdate.DiscoverCodexBin(ctx, f, integrity)
}

func dependencyRef(pkg, ref string) (name, version string, err error) {
	if alias, ok := strings.CutPrefix(ref, "npm:"); ok {
		at := strings.LastIndex(alias, "@")
		if at <= 0 {
			return "", "", errors.New("npm native package alias has no version")
		}
		pkg, ref = alias[:at], alias[at+1:]
	}
	if ref == "" || strings.ContainsAny(ref, "~^*<>= /\\") {
		return "", "", fmt.Errorf("npm native package %s needs an exact version", pkg)
	}
	return pkg, ref, nil
}
