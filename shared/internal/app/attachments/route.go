package attachments

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
)

// FetchRoute is the path of the internal attachment byte/text endpoint,
// mounted only on the trusted transport that also carries X-Attachment-Fetch-Key
// (never the public session-authenticated API). [BuildFetchURL] and the
// HTTP handler that parses it are the only two places that know this
// shape.
const FetchRoute = attachment.FetchPath

// BuildFetchURL builds the address [Describe] hands the runner for one
// attachment: baseURL plus [FetchRoute], the media id, the owning run, the
// token's expiry and the token itself as query parameters.
func BuildFetchURL(baseURL, runID, mediaID string, expiresAt time.Time, token string) string {
	q := url.Values{
		"run":     {runID},
		"expires": {strconv.FormatInt(expiresAt.UnixMilli(), 10)},
	}
	if token != "" {
		q.Set("token", token)
	}
	return strings.TrimRight(baseURL, "/") + FetchRoute + url.PathEscape(mediaID) + "?" + q.Encode()
}

// ParseFetchQuery reads the run, expiry and token query parameters
// [BuildFetchURL] wrote, for the HTTP handler that verifies them via
// [attachment.VerifyFetch]. It returns false when any of them is missing
// or the expiry does not parse.
func ParseFetchQuery(q url.Values) (runID, token string, expiresAt time.Time, ok bool) {
	runID, token = q.Get("run"), q.Get("token")
	raw := q.Get("expires")
	if runID == "" || token == "" || raw == "" {
		return "", "", time.Time{}, false
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return "", "", time.Time{}, false
	}
	return runID, token, time.UnixMilli(ms).UTC(), true
}
