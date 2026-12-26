package webpage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/htmltext"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
)

// Page holds the public text and the final address after all redirects.
type Page struct{ URL, Title, Text string }

const maxBodyBytes = 4 << 20

var (
	phone  = regexp.MustCompile(`(?:\p{Nd}[\s().+-]*){7}`)
	opaque = regexp.MustCompile(`[a-zA-Z0-9_+/=-]{32,}`)
)

func pageError(code, cause string) *Error {
	return &Error{Code: code, Cause: cause, Action: "Try another public source."}
}

func pageURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 1024 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return nil, pageError("address", "Only public HTTPS addresses without credentials are allowed")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicAddress(ip) {
		return nil, pageError("address", "This address is outside the public Internet")
	}
	if len(u.RawQuery) > 200 {
		return nil, pageError("query", "The query exceeds 200 bytes")
	}
	query := u.RawQuery
	for range 3 {
		decoded, err := url.PathUnescape(query)
		if err != nil || !utf8.ValidString(decoded) || strings.ContainsFunc(decoded, unicode.IsControl) || strings.Contains(decoded, "@") || phone.MatchString(decoded) || opaque.MatchString(decoded) {
			return nil, pageError("query", "The query contains contact details, an opaque value or invalid text")
		}
		if !strings.Contains(decoded, "%") {
			query = ""
			break
		}
		query = decoded
	}
	if query != "" {
		return nil, pageError("query", "The query contains nested encoding")
	}
	u.Fragment, u.RawFragment = "", ""
	return u, nil
}

// Read reads one public page without a browser, cookies or environment proxies.
func Read(ctx context.Context, rawURL string) (Page, error) {
	transport := &http.Transport{DialContext: DialPublic, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10}
	return readPage(ctx, rawURL, transport)
}

func readPage(ctx context.Context, raw string, transport http.RoundTripper) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for redirects := 0; redirects <= 5; redirects++ {
		u, err := pageURL(raw)
		if err != nil {
			return Page{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
		if err != nil {
			return Page{}, pageError("address", "The page address is invalid")
		}
		req.Header.Set("User-Agent", "Breans")
		resp, err := client.Do(req)
		if errors.Is(err, netguard.ErrRefused) {
			return Page{}, pageError("address", "This address is outside the public Internet")
		}
		if err != nil {
			return Page{}, pageError("unavailable", "The page could not be opened")
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			next, err := resp.Location()
			_ = resp.Body.Close()
			if err != nil {
				return Page{}, pageError("redirect", "The page redirected to an invalid address")
			}
			raw = next.String()
			continue
		case http.StatusOK:
			return pageBody(u.String(), resp)
		default:
			_ = resp.Body.Close()
			return Page{}, pageError("refused", "The site refused access to the page")
		}
	}
	return Page{}, pageError("redirect", "The page redirected more than five times")
}

func pageBody(address string, resp *http.Response) (Page, error) {
	defer func() { _ = resp.Body.Close() }()
	header := resp.Header.Get("Content-Type")
	kind, params, err := mime.ParseMediaType(header)
	if kind == "application/pdf" {
		return Page{}, pageError("pdf", "PDF files cannot be read here")
	}
	if err != nil || kind != "text/plain" && kind != "text/html" && kind != "application/xhtml+xml" {
		return Page{}, pageError("format", "Only text and HTML pages are supported")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return Page{}, pageError("unavailable", "The page could not be read")
	}
	enc, _, certain := charset.DetermineEncoding(data, header)
	if certain || params["charset"] != "" || !utf8.Valid(data) {
		data, err = enc.NewDecoder().Bytes(data)
		if err != nil {
			return Page{}, pageError("encoding", "The page encoding is not supported")
		}
	}
	page := Page{URL: address, Text: string(data)}
	if kind != "text/plain" {
		page.Title = pageTitle(data)
		page.Text = htmltext.Plain(page.Text)
	}
	page.Text = strings.TrimSpace(strings.ReplaceAll(page.Text, "\x00", " "))
	if page.Text == "" {
		return Page{}, pageError("empty", "The page has no readable text without a browser")
	}
	return page, nil
}

func pageTitle(data []byte) string {
	reader := html.NewTokenizer(bytes.NewReader(data))
	for {
		switch reader.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken:
			name, _ := reader.TagName()
			if string(name) == "title" && reader.Next() == html.TextToken {
				title := strings.Join(strings.Fields(strings.ReplaceAll(string(reader.Text()), "\x00", " ")), " ")
				if utf8.RuneCountInString(title) > 240 {
					return string([]rune(title)[:240])
				}
				return title
			}
		}
	}
}
