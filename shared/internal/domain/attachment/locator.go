package attachment

import (
	"net/url"
	"strconv"
	"strings"
	"time"
)

// FetchPath is the private object-read route shared by the producer and runner.
const FetchPath = "/internal/v1/attachments/"

// DetachFetch removes the ephemeral bearer from an exact run/media locator.
// Durable PC input retains its original deadline; the trusted host signs only
// immediately before reading. This does not authorize an object read itself.
func DetachFetch(raw, runID, mediaID string) (string, error) {
	u, _, _, _, err := fetchLocator(raw)
	if err != nil || u.Query().Get("run") != runID || u.Path != FetchPath+mediaID {
		return "", ErrUnauthorized
	}
	q := u.Query()
	q.Del("token")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// DetachFetchAt requires the locator's original millisecond deadline in addition
// to its run and media binding. It never refreshes or extends an accepted URL.
func DetachFetchAt(raw, runID, mediaID string, deadline time.Time) (string, error) {
	_, _, _, expiry, err := fetchLocator(raw)
	if err != nil || deadline.IsZero() || expiry.UnixMilli() != deadline.UnixMilli() {
		return "", ErrUnauthorized
	}
	return DetachFetch(raw, runID, mediaID)
}

// SignFetchLocator converts a tokenless private locator into one immediate
// request. Historical signed locators retain their independent HMAC behavior.
func SignFetchLocator(raw, secret string) (string, error) {
	u, runID, mediaID, expiry, err := fetchLocator(raw)
	if err != nil || secret == "" {
		return "", ErrUnauthorized
	}
	q := u.Query()
	if q.Get("token") == "" {
		q.Set("token", SignFetch(secret, runID, mediaID, expiry))
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func fetchLocator(raw string) (u *url.URL, runID, mediaID string, expiry time.Time, err error) {
	u, err = url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" || !strings.HasPrefix(u.Path, FetchPath) {
		return nil, "", "", time.Time{}, ErrUnauthorized
	}
	mediaID = strings.TrimPrefix(u.Path, FetchPath)
	q := u.Query()
	ms, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil || ms <= 0 || mediaID == "" || strings.ContainsAny(mediaID, "/\\") || mediaID == "." || mediaID == ".." || q.Get("run") == "" || len(q["run"]) != 1 || len(q["expires"]) != 1 || len(q["token"]) > 1 {
		return nil, "", "", time.Time{}, ErrUnauthorized
	}
	return u, q.Get("run"), mediaID, time.UnixMilli(ms).UTC(), nil
}
