package personalupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// ErrNotFound reports that the feed has no file under the requested name. It is how the key chain ends.
var ErrNotFound = errors.New("personal update: file not found in the feed")

// Source opens the files of a feed by their relative names, such as release.json or keys/2.json. The adapter
// internal/adapters/personalfeed reads them from the origin under /personal/; DirSource reads a feed that the
// installer downloaded into one directory.
type Source interface {
	// Open returns the content of the named file, or ErrNotFound when the feed does not have it.
	Open(ctx context.Context, rel string) (io.ReadCloser, error)
}

// FeedFunc returns the source of the feed at an origin. The updater calls it once per check; the program passes the
// HTTP adapter, and tests pass a directory.
type FeedFunc func(origin string) (Source, error)

// relPattern admits the names that a feed serves: letters, digits, dots, dashes, underscores and single slashes.
var relPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// validRel reports whether rel is a safe relative name of a feed file.
func validRel(rel string) bool {
	return relPattern.MatchString(rel) && !strings.Contains(rel, "..")
}

// ParseOrigin checks a feed address and returns its scheme and host. Only https is allowed, plus http for loopback
// hosts, which the development stand uses. The address has no user, query, fragment or path, because the feed lives
// under the fixed path /personal/.
func ParseOrigin(text string) (*url.URL, error) {
	text = strings.TrimSuffix(strings.TrimSpace(text), "/")
	u, err := url.Parse(text)
	if err != nil || u.Host == "" {
		return nil, errors.New("the feed address is not a URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return nil, errors.New("the feed address has a user, query, fragment or path")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return nil, errors.New("the feed address must use https, except on loopback")
		}
	default:
		return nil, errors.New("the feed address must start with https://")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// loopbackHost reports whether host names the loopback interface.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// DirSource reads a feed that was downloaded into one directory.
type DirSource struct {
	// Dir is the directory that holds the feed files.
	Dir string
}

// Open opens a file of the directory. A missing file is ErrNotFound.
func (d DirSource) Open(_ context.Context, rel string) (io.ReadCloser, error) {
	if !validRel(rel) {
		return nil, fmt.Errorf("%w: unsafe feed name", ErrPayload)
	}
	f, err := os.Open(filepath.Join(d.Dir, rel)) //nolint:gosec // the feed directory is the one this installer downloaded into
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", rel, err)
	}
	return f, nil
}

// readCapped reads a whole feed file of at most limit bytes. A larger file is an error of the document, not a
// transport error: it is refused as ErrInvalid.
func readCapped(ctx context.Context, src Source, rel string, limit int64) ([]byte, error) {
	rc, err := src.Open(ctx, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read %s: %w", ErrTransient, rel, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", personalrelease.ErrInvalid, rel, limit)
	}
	return data, nil
}
