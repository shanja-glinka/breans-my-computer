package meetings

import (
	"net/url"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
)

// Meeting is a link of a meeting as a [LinkParser] reads it: its platform, the room it names whatever the form of the link,
// and the canonical link to enter by.
type Meeting struct{ Platform, Room, Link string }

// LinkParser reads a meeting link; it answers an error for anything that is not a meeting of a supported platform.
type LinkParser func(raw string) (Meeting, error)

// LinkBasis returns the first of the owner's links that is exactly the canonical link.
func LinkBasis(parse LinkParser, canonical string, links []meetingv1.Link) (meetingv1.Link, bool) {
	i := slices.IndexFunc(links, func(link meetingv1.Link) bool {
		other, err := parse(link.URL)
		return err == nil && other.Link == canonical
	})
	if i < 0 {
		return meetingv1.Link{}, false
	}
	return links[i], true
}

// SafeLink is a link without its query and fragment, which may carry the meeting password: the form for output.
func SafeLink(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	u.RawQuery, u.Fragment, u.User, u.ForceQuery = "", "", nil, false
	return u.String()
}

func computerAdmission(parse LinkParser, scope string, meeting Meeting, basis meetingv1.Link) (string, bool) {
	u, err := url.Parse(meeting.Link)
	if err != nil || !meetingv1.ValidPersonalScope(scope) || basis.URL != meeting.Link || u.Path != "/call-notes" ||
		len(basis.ComputerPass) != 43 || basis.ComputerPass == u.Fragment {
		return "", false
	}
	u.Fragment = basis.ComputerPass
	admission, err := parse(u.String())
	if err != nil || admission.Platform != "breans" {
		return "", false
	}
	return admission.Link, true
}
