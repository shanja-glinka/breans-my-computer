package meetingengine

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Platform is a meeting service the engine can attend.
type Platform string

// The platforms.
const (
	Breans   Platform = "breans"
	Telemost Platform = "telemost"
	Meet     Platform = "meet"
	Zoom     Platform = "zoom"
	Teams    Platform = "teams"
	Jitsi    Platform = "jitsi"
)

// ErrLink reports a link that is not a meeting of a supported platform.
var ErrLink = errors.New("meetingengine: not a link to a supported meeting")

// maxLinkBytes bounds a meeting link; Teams links carry a long context.
const maxLinkBytes = 2048

// Link is a meeting link in its canonical form. URL may carry the meeting password: print the Link, not the URL.
type Link struct {
	Platform Platform
	URL      string
	ID       string
}

// String is the link without its query, safe for logs and messages.
func (l Link) String() string {
	u, _, _ := strings.Cut(l.URL, "#")
	u, _, _ = strings.Cut(u, "?")
	return u
}

func linkError(reason string) error { return fmt.Errorf("%w: %s", ErrLink, reason) }

func match(pattern, s string) []string { return regexp.MustCompile(pattern).FindStringSubmatch(s) }

// ParseLink accepts a link from a closed list of hosts and path forms and returns its canonical form: only https, no user
// part, no port, no fragment, and only the query values the platform needs.
func ParseLink(raw string) (Link, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > maxLinkBytes {
		return Link{}, linkError("the link is too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Link{}, linkError("the link cannot be read")
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" || strings.Contains(u.Host, ":") {
		return Link{}, linkError("only https links without a user part or a port")
	}
	host := strings.ToLower(u.Host)
	p := strings.TrimSuffix(u.EscapedPath(), "/")
	q := u.Query()
	switch {
	case host == "telemost.yandex.ru" || host == "telemost.360.yandex.ru":
		if m := match(`^/(j|private-join)/([0-9A-Za-z_-]{6,64})$`, p); m != nil {
			return Link{Platform: Telemost, URL: "https://" + host + "/" + m[1] + "/" + m[2], ID: m[2]}, nil
		}
	case host == "meet.google.com":
		if m := match(`^/([a-z]{3}-[a-z]{4}-[a-z]{3})$`, strings.ToLower(p)); m != nil {
			return Link{Platform: Meet, URL: "https://meet.google.com/" + m[1], ID: m[1]}, nil
		}
	case zoomHost(host):
		return zoomLink(p, q.Get("pwd"))
	case host == "teams.microsoft.com" || host == "teams.live.com":
		return teamsLink(host, p, q)
	case host == "meet.jit.si" || host == "meet.ffmuc.net":
		return jitsiLink(host, p, 1)
	case host == "8x8.vc":
		return jitsiLink(host, p, 2)
	}
	return Link{}, linkError("unknown service or form of link")
}

func zoomHost(host string) bool {
	return host == "zoom.us" || match(`^[a-z0-9-]+(\.[a-z0-9-]+)*\.zoom\.us$`, host) != nil
}

// zoomLink leads every form of a Zoom invitation to the web client (the form of vexa, Apache-2.0).
func zoomLink(p, pwd string) (Link, error) {
	m := match(`^/(?:j|wc/join)/([0-9]{9,12})$`, p)
	if m == nil {
		m = match(`^/wc/([0-9]{9,12})(?:/join)?$`, p)
	}
	if m == nil {
		return Link{}, linkError("a Zoom link looks like https://zoom.us/j/<number>")
	}
	out := "https://app.zoom.us/wc/" + m[1] + "/join"
	if pwd != "" {
		if match(`^[A-Za-z0-9._-]{1,128}$`, pwd) == nil {
			return Link{}, linkError("the Zoom password has unexpected characters")
		}
		out += "?pwd=" + url.QueryEscape(pwd)
	}
	return Link{Platform: Zoom, URL: out, ID: m[1]}, nil
}

func teamsLink(host, p string, q url.Values) (Link, error) {
	if m := match(`^/meet/([0-9]{6,20})$`, p); m != nil {
		out := "https://" + host + "/meet/" + m[1]
		if pass := q.Get("p"); pass != "" {
			out += "?p=" + url.QueryEscape(pass)
		}
		return Link{Platform: Teams, URL: out, ID: m[1]}, nil
	}
	m := match(`^/l/meetup-join/(19(?:%3[aA]|:)[A-Za-z0-9_.%-]{5,200}(?:%40|@)thread\.(?:v2|tacv2))/([0-9]{1,20})$`, p)
	if m == nil || host != "teams.microsoft.com" {
		return Link{}, linkError("a Teams link is /meet/<number> or /l/meetup-join/…")
	}
	out := "https://" + host + "/l/meetup-join/" + m[1] + "/" + m[2]
	if c := q.Get("context"); c != "" {
		out += "?context=" + url.QueryEscape(c)
	}
	return Link{Platform: Teams, URL: out, ID: m[1]}, nil
}

// jitsiLink takes a room of segments path segments; the fragment, which Jitsi reads as configuration, is dropped.
func jitsiLink(host, p string, segments int) (Link, error) {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(parts) != segments {
		return Link{}, linkError("a Jitsi link names one room")
	}
	for _, part := range parts {
		plain, err := url.PathUnescape(part)
		if err != nil || match(`^[\p{L}\p{N}_.~ -]{1,128}$`, plain) == nil || strings.Trim(plain, ". ") == "" {
			return Link{}, linkError("the room name has unexpected characters")
		}
	}
	return Link{Platform: Jitsi, URL: "https://" + host + "/" + strings.Join(parts, "/"), ID: strings.Join(parts, "/")}, nil
}

// signInHost reports a sign-in page of a platform: a top-level navigation there means the meeting asks for an account.
func signInHost(p Platform, host string) bool {
	switch p {
	case Telemost:
		return host == "passport.yandex.ru" || host == "sso.passport.yandex.ru"
	case Meet:
		return host == "accounts.google.com"
	case Teams:
		return host == "login.microsoftonline.com" || host == "login.live.com" || host == "login.microsoft.com"
	case Zoom, Jitsi:
		return false
	}
	return false
}

// allowedPage reports whether the meeting's top-level document may be at raw: the pages of the platform of link and its
// sign-in pages, over https. Everything else is stopped before it loads.
func allowedPage(link Link, raw string) bool {
	if raw == "about:blank" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if signInHost(link.Platform, host) {
		return true
	}
	switch link.Platform {
	case Breans:
		own, parseErr := url.Parse(link.URL)
		return parseErr == nil && u.Host == own.Host && u.EscapedPath() == "/call-notes" && u.RawQuery == "" && (u.Fragment == "" || u.Fragment == own.Fragment)
	case Telemost:
		return host == "telemost.yandex.ru" || host == "telemost.360.yandex.ru"
	case Meet:
		return host == "meet.google.com"
	case Zoom:
		return zoomHost(host)
	case Teams:
		return host == "teams.microsoft.com" || host == "teams.live.com" || host == "teams.cloud.microsoft"
	case Jitsi:
		own, err := url.Parse(link.URL)
		return err == nil && host == own.Hostname()
	}
	return false
}
