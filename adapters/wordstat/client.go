package wordstat

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/redact"
)

const (
	// Host is the sole destination of a Wordstat request.
	Host        = "searchapi.api.cloud.yandex.net"
	maxResponse = 4 << 20
)

// Client sends requests with the owner's credentials and never includes
// them in the URL or in diagnostics.
type Client struct {
	key, folder string
	http        *http.Client
}

// New prepares a client for one registry selection. A blank folder leaves
// the choice of service account folder to Yandex.
func New(key, folder string) (*Client, error) {
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return nil, errors.New("add YANDEX_SEARCH_API_KEY under My Computer → What it can do → Variables, allow searchapi.api.cloud.yandex.net, or provide a Wordstat table. Never paste the key in chat")
	}
	if utf8.RuneCountInString(folder) > 50 || strings.ContainsAny(folder, " \t\r\n") {
		return nil, errors.New("check YANDEX_FOLDER_ID in the computer registry")
	}
	return &Client{
		key: key, folder: folder,
		http: &http.Client{
			Transport:     guardedTransport(os.Getenv("SSL_CERT_FILE")),
			Timeout:       20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// guardedTransport trusts the roots the guard gave the command. On macOS Go asks a
// system service about a certificate, and the guard keeps that service closed.
func guardedTransport(rootsFile string) *http.Transport {
	t := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second}
	if raw, err := os.ReadFile(rootsFile); err == nil { //nolint:gosec // set by the guard beside the private folder
		if roots := x509.NewCertPool(); roots.AppendCertsFromPEM(raw) {
			t.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		}
	}
	return t
}

// Statistics keeps similar queries separate from phrases containing the
// requested words. Only topRequests returns a total.
type Statistics struct {
	Total        json.Number `json:"totalCount"`
	Results      []Row       `json:"results"`
	Associations []Row       `json:"associations"`
}

// Row is a phrase, a time bucket or a region. Number accepts both the
// quoted integers in the REST schema and numeric shares in API responses.
type Row struct {
	Phrase   string      `json:"phrase"`
	Region   string      `json:"region"`
	Date     time.Time   `json:"date"`
	Count    json.Number `json:"count"`
	Share    json.Number `json:"share"`
	Affinity json.Number `json:"affinityIndex"`
}

// Lookup performs exactly one of GetTop, GetDynamics or GetRegionsDistribution.
func (c *Client) Lookup(ctx context.Context, q Query) (Statistics, error) {
	if q.operation == "" {
		return Statistics{}, errors.New("missing Wordstat operation")
	}
	q.body.FolderID = c.folder
	body, err := json.Marshal(q.body)
	if err != nil {
		return Statistics{}, errors.New("invalid Wordstat parameters")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+Host+"/v2/wordstat/"+q.operation, bytes.NewReader(body))
	if err != nil {
		return Statistics{}, errors.New("cannot prepare the Wordstat request")
	}
	req.Header.Set("Authorization", "Api-Key "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return Statistics{}, errors.New("could not reach Wordstat. Check the connection and registry addresses before retrying")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Statistics{}, statusError(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse || !utf8.Valid(data) {
		return Statistics{}, errors.New("incomplete or oversized Wordstat response. Request fewer results")
	}
	var stats Statistics
	if json.Unmarshal(data, &stats) != nil || !stats.valid(q.operation) {
		return Statistics{}, errors.New("invalid Wordstat response. No frequencies can be reported")
	}
	mask := redact.New(map[string]string{"key": c.key, "folder": c.folder})
	for _, rows := range [][]Row{stats.Results, stats.Associations} {
		for _, row := range rows {
			if mask.Contains([]byte(row.Phrase)) {
				return Statistics{}, errors.New("withheld Wordstat response")
			}
		}
	}
	return stats, nil
}

func (s Statistics) valid(op string) bool {
	if op == "topRequests" {
		return count(s.Total) && phrases(s.Results) && phrases(s.Associations)
	}
	if s.Results == nil || len(s.Associations) > 0 {
		return false
	}
	for _, row := range s.Results {
		switch op {
		case "dynamics":
			if row.Date.IsZero() {
				return false
			}
		case "regions":
			if !positiveID(row.Region) || !metric(row.Affinity) {
				return false
			}
		default:
			return false
		}
		if !count(row.Count) || !metric(row.Share) {
			return false
		}
	}
	return true
}

func count(n json.Number) bool {
	v, err := n.Int64()
	return err == nil && v >= 0
}

func phrases(rows []Row) bool {
	for _, row := range rows {
		if !count(row.Count) || !validPhrase(row.Phrase) {
			return false
		}
	}
	return true
}

func metric(n json.Number) bool {
	if n == "" {
		return true
	}
	v, err := n.Float64()
	return err == nil && v >= 0 && !math.IsInf(v, 0)
}

func statusError(status int) error {
	switch status {
	case http.StatusBadRequest:
		return errors.New("invalid Wordstat request. Check the phrase, dates, region and YANDEX_FOLDER_ID")
	case http.StatusUnauthorized:
		return errors.New("could not authenticate to Wordstat. Check YANDEX_SEARCH_API_KEY, its expiry and yc.search-api.execute scope")
	case http.StatusPaymentRequired:
		return errors.New("activate billing for the Yandex Cloud account")
	case http.StatusForbidden:
		return errors.New("access to Wordstat denied. Check the search-api.webSearch.user role, folder and active billing account")
	case http.StatusTooManyRequests:
		return errors.New("reached the Wordstat quota. Stop collecting and check the quota before trying later")
	case http.StatusRequestTimeout, http.StatusGatewayTimeout, http.StatusServiceUnavailable, http.StatusInternalServerError:
		return errors.New("temporarily unable to query Wordstat. Try later or provide a table")
	default:
		return errors.New("request to Wordstat failed. Check service access or provide a table")
	}
}
