package meetingengine

import (
	"errors"
	"strings"
	"testing"
)

func TestParseLink(t *testing.T) {
	ok := map[string]struct {
		platform Platform
		url      string
	}{
		"https://telemost.yandex.ru/j/12345678901234":                   {Telemost, "https://telemost.yandex.ru/j/12345678901234"},
		"https://telemost.360.yandex.ru/j/1234567890/?utm=1#x":          {Telemost, "https://telemost.360.yandex.ru/j/1234567890"},
		"https://telemost.yandex.ru/private-join/1234567890":            {Telemost, "https://telemost.yandex.ru/private-join/1234567890"},
		"https://MEET.google.com/abc-defg-hij?authuser=1":               {Meet, "https://meet.google.com/abc-defg-hij"},
		"https://zoom.us/j/1234567890?pwd=Ab3.x-y_1":                    {Zoom, "https://app.zoom.us/wc/1234567890/join?pwd=Ab3.x-y_1"},
		"https://us05web.zoom.us/wc/join/123456789":                     {Zoom, "https://app.zoom.us/wc/123456789/join"},
		"https://app.zoom.us/wc/12345678901/join?pwd=a&zak=secret":      {Zoom, "https://app.zoom.us/wc/12345678901/join?pwd=a"},
		"https://teams.microsoft.com/meet/123456789012?p=AbC":           {Teams, "https://teams.microsoft.com/meet/123456789012?p=AbC"},
		"https://teams.live.com/meet/9876543210":                        {Teams, "https://teams.live.com/meet/9876543210"},
		"https://meet.jit.si/SomeRoom#config.startWithAudioMuted=false": {Jitsi, "https://meet.jit.si/SomeRoom"},
		"https://meet.ffmuc.net/%D0%BA%D0%BE%D0%BC%D0%BD":               {Jitsi, "https://meet.ffmuc.net/%D0%BA%D0%BE%D0%BC%D0%BD"},
		"https://8x8.vc/vpaas-1/room":                                   {Jitsi, "https://8x8.vc/vpaas-1/room"},
		"https://teams.microsoft.com/l/meetup-join/19%3ameeting_AbC%40thread.v2/0?context=%7b%22Tid%22%3a%22x%22%7d": {
			Teams, "https://teams.microsoft.com/l/meetup-join/19%3ameeting_AbC%40thread.v2/0?context=%7B%22Tid%22%3A%22x%22%7D",
		},
	}
	for raw, want := range ok {
		got, err := ParseLink(" " + raw + " ")
		if err != nil || got.Platform != want.platform || got.URL != want.url {
			t.Errorf("ParseLink(%q) = %q %q %v, want %q %q", raw, got.Platform, got.URL, err, want.platform, want.url)
		}
		if err == nil && !allowedPage(got, got.URL) {
			t.Errorf("the canonical link of %q is not an allowed page", raw)
		}
		if err == nil && strings.Contains(got.String(), "?") {
			t.Errorf("String() of %q keeps the query", raw)
		}
	}
	for _, raw := range []string{
		"http://meet.google.com/abc-defg-hij", "https://user@meet.google.com/abc-defg-hij", "https://meet.google.com:443/abc-defg-hij",
		"https://meet.google.com/abc", "https://meet.google.com.evil.example/abc-defg-hij", "https://evil.example/j/1234567890",
		"https://zoom.us.evil.example/j/1234567890", "https://evilzoom.us/j/1234567890", "https://zoom.us/test",
		"https://zoom.us/j/1234567890?pwd=a%26b", "https://telemost.yandex.ru.evil.example/j/1234567890",
		"https://telemost.yandex.ru/j/1234567890/../../x", "https://telemost.yandex.com/j/1234567890",
		"https://teams.live.com/l/meetup-join/19%3ax%40thread.v2/0", "https://meet.jit.si/", "https://meet.jit.si/a/b",
		"https://meet.jit.si/..", "https://meet.jit.si/a%2Fb", "https://8x8.vc/room", "https://meet.jit.si./room",
		"file:///etc/passwd", "javascript:alert(1)", "https:meet.jit.si/room", "",
	} {
		if got, err := ParseLink(raw); !errors.Is(err, ErrLink) {
			t.Errorf("ParseLink(%q) = %v %v, want ErrLink", raw, got.URL, err)
		}
	}
}

func TestAllowedPage(t *testing.T) {
	meet, _ := ParseLink("https://meet.google.com/abc-defg-hij")
	jitsi, _ := ParseLink("https://meet.ffmuc.net/room")
	for _, c := range []struct {
		link Link
		url  string
		want bool
	}{
		{meet, "https://meet.google.com/abc-defg-hij?hl=en", true},
		{meet, "https://accounts.google.com/signin", true},
		{meet, "about:blank", true},
		{meet, "http://meet.google.com/abc", false},
		{meet, "https://www.google.com/", false},
		{meet, "https://meet.google.com:8443/", false},
		{meet, "https://x@meet.google.com/", false},
		{meet, "data:text/html,x", false},
		{jitsi, "https://meet.ffmuc.net/other", true},
		{jitsi, "https://meet.jit.si/room", false},
	} {
		if got := allowedPage(c.link, c.url); got != c.want {
			t.Errorf("allowedPage(%s, %q) = %v", c.link, c.url, got)
		}
	}
}
