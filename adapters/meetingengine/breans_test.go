package meetingengine

import (
	"strings"
	"testing"
)

func TestComputerCallStaysOnTheInstalledOrigin(t *testing.T) {
	const site = "https://chat.example.org"
	invite := strings.Repeat("A", 43)
	raw := site + "/call-notes#" + invite
	l, err := ParseAtOrigin(raw, site)
	if err != nil || l.Platform != Breans || !allowedPage(l, raw) || l.URL != raw || strings.Contains(l.String(), invite) || strings.Contains(l.ID, invite) {
		t.Fatal("invalid invitation handling")
	}
	for _, bad := range []string{site + ".example.net/call-notes#" + invite, site + "/call-notes?x#" + invite, site + "/other#" + invite, raw + "!", site + "/call-notes#" + strings.Repeat("B", 43)} {
		if _, err := ParseAtOrigin(bad, site); err == nil || allowedPage(l, bad) {
			t.Fatal("accepted a different destination or invite")
		}
	}
	if _, err := ParseAtOrigin(raw, ""); err == nil {
		t.Fatal("accepted without installation")
	}
}
