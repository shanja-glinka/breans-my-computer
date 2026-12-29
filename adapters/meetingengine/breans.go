package meetingengine

import (
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
)

// ParseAtOrigin extends ParseLink with one private, listen-only page on the installed service.
// Never allow a URL in a message to choose the origin of that page or a browser profile.
func ParseAtOrigin(raw, origin string) (Link, error) {
	raw = strings.TrimSpace(raw)
	if origin == "" || !strings.HasPrefix(raw, origin+"/call-notes#") {
		return ParseLink(raw)
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxLinkBytes || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Port() != "" ||
		u.Scheme+"://"+u.Host != origin || raw != origin+"/call-notes#"+u.Fragment {
		return Link{}, ErrLink
	}
	token, err := base64.RawURLEncoding.Strict().DecodeString(u.Fragment)
	if err != nil || len(token) != 32 || len(u.Fragment) != 43 {
		return Link{}, ErrLink
	}
	// A room identifier can be printed; the single-use fragment cannot.
	id := sha256.Sum256(token)
	return Link{Platform: Breans, URL: raw, ID: base64.RawURLEncoding.EncodeToString(id[:])}, nil
}

// The room roster already announces recording to everyone before the host gives permission.
// A release of that permission or the end of the call closes the receive-only page.
func breansSpec() spec {
	return spec{
		url:            func(link, _ string) string { return link },
		lang:           "en-US",
		inside:         []rule{css("[data-call-notes=connected]")},
		waiting:        []rule{css("[data-call-notes=waiting]")},
		refusals:       []refusalRule{{ReasonBadLink, []rule{css("[data-call-notes=failed]")}}},
		ended:          []rule{css("[data-call-notes=ended]"), css("[data-call-notes=failed]")},
		leave:          []rule{css("[data-call-leave]")},
		participantsJS: "Array.from(document.querySelectorAll('[data-call-speaker]'), el => el.textContent)",
		tracksJS:       "Object.fromEntries(Array.from(document.querySelectorAll('[data-call-track]'), el => [el.dataset.callTrack,el.textContent]))",
	}
}
