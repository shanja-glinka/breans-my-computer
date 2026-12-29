// Package meetingv1 is what the server, the computer and the program "workcore meeting" share about the basis of a meeting
// command (IMPL-117): which tool commands are meeting commands, the scopes a job belongs to and the links the owner wrote.
// The messenger and the host worker read it here, without the package of the jobs.
package meetingv1

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Operation returns the operation of "workcore meeting" the command of a tool runs, such as "join"; "" for any other command.
// The server, the computer and the Work core ask this one function: a command it does not recognise gets no basis, and the
// program refuses without one.
func Operation(command string) string {
	words := strings.Fields(command)
	if len(words) < 3 || words[0] != "workcore" || words[1] != "meeting" {
		return ""
	}
	return words[2]
}

// The bounds of the links the owner wrote that travel with a tool call.
const (
	MaxLinks      = 64
	MaxLinkBytes  = 2048
	MaxLinksBytes = 16 << 10
)

// Message is a message the owner wrote; At is zero where messages carry no time, as in a Work, which orders its messages by
// Seq instead.
type Message struct {
	ID, Text string
	At       time.Time
	Seq      int64
}

// Link is the basis of a join: a link to a meeting exactly as the owner wrote it, with the message that holds it.
type Link struct {
	URL string `json:"url"`
	// ComputerPass travels in the private tool basis of the owner's personal computer only.
	// The URL written in a conversation is never itself a credential for joining a Breans room.
	ComputerPass string    `json:"computerPass,omitempty"`
	Message      string    `json:"message"`
	At           time.Time `json:"at,omitzero"`
	Seq          int64     `json:"seq,omitzero"`
}

// The punctuation a sentence puts after a link; no link of a meeting platform ends with one of these.
const afterLink = ".,;:!?}*…»”"

var invitation = regexp.MustCompile(`^[a-zA-Z0-9_-]{43}$`)

var linkPattern = regexp.MustCompile(`https://[^\s<>"'\x60|()\[\]]+`)

// The host and the path of a link to a meeting on a supported platform, loosely.
var meetingPath = regexp.MustCompile(`^(?:telemost(?:\.360)?\.yandex\.ru/(?:j|private-join)/[^/]+` +
	`|meet\.google\.com/(?i:[a-z]{3}-[a-z]{4}-[a-z]{3})` +
	`|(?:[a-z0-9.-]+\.)?zoom\.us/(?:j|wc/join|wc)/[0-9]+(?:/join)?` +
	`|teams\.(?:microsoft|live)\.com/(?:meet|l/meetup-join)/.+` +
	`|meet\.(?:jit\.si|ffmuc\.net)/[^/]+` +
	`|8x8\.vc/[^/]+/[^/]+)/?$`)

// meetingPage reports a link that may name a meeting. The command on the owner's computer judges the link in full; here the
// other pages of the platforms (help, sign-in, schedule) are only kept from taking the places of the meetings.
func meetingPage(link string) bool {
	u, err := url.Parse(link)
	// The installed computer checks the exact feed origin again before navigation.
	if err == nil && u.EscapedPath() == "/call-notes" {
		return u.Host != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && invitation.MatchString(u.Fragment) && u.RawFragment == ""
	}
	return err == nil && meetingPath.MatchString(strings.ToLower(u.Host)+u.EscapedPath())
}

// OwnerLinks lists the links to meetings of the messages the owner wrote, in their order (give the newest first), each once
// with its newest message, within the bounds.
func OwnerLinks(messages []Message) []Link {
	var out []Link
	total := 0
	for _, message := range messages {
		for _, raw := range linkPattern.FindAllString(message.Text, -1) {
			cut := strings.TrimRight(raw, afterLink)
			forms := []string{cut}
			// A password in the query may itself end with a dot: that dot and the end of a sentence look alike, so both go.
			if strings.Contains(cut, "?") && strings.HasPrefix(raw[len(cut):], ".") {
				forms = append(forms, cut+".")
			}
			for _, form := range forms {
				link := Link{URL: form, Message: message.ID, At: message.At, Seq: message.Seq}
				if len(form) > MaxLinkBytes || !meetingPage(form) || slices.ContainsFunc(out, func(l Link) bool { return l.URL == form }) {
					continue
				}
				data, err := json.Marshal(link)
				if err != nil || len(out) >= MaxLinks || total+len(data)+2 > MaxLinksBytes {
					return out
				}
				out = append(out, link)
				total += len(data) + 1
			}
		}
	}
	return out
}

// EncodeLinks is the form the links travel in; "" for none.
func EncodeLinks(links []Link) string {
	if len(links) == 0 {
		return ""
	}
	data, err := json.Marshal(links)
	if err != nil {
		return ""
	}
	return string(data)
}

// DecodeLinks reads what [EncodeLinks] wrote; anything else is no basis.
func DecodeLinks(s string) []Link {
	var out []Link
	if len(s) > MaxLinksBytes || json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// The kinds of scope a job belongs to.
const (
	workScope     = "work:"
	personalScope = "personal:"
	maxScopeBytes = 300
)

// WorkScope is the scope of the jobs of a Work.
func WorkScope(workID string) string { return workScope + workID }

// PersonalScope is the scope of the jobs of an agent in a personal conversation.
func PersonalScope(conversationID, agentID string) string {
	return personalScope + conversationID + ":" + agentID
}

// WorkOf returns the Work of a Work scope.
func WorkOf(scope string) (string, bool) {
	id, ok := strings.CutPrefix(scope, workScope)
	return id, ok && id != ""
}

// ValidPersonalScope reports a scope of a personal conversation: its conversation and agent, without spaces or control characters.
func ValidPersonalScope(scope string) bool {
	rest, ok := strings.CutPrefix(scope, personalScope)
	if !ok || len(scope) > maxScopeBytes {
		return false
	}
	conversation, agent, ok := strings.Cut(rest, ":")
	return ok && conversation != "" && agent != "" && plain(rest)
}

// ValidScope reports a scope of either kind.
func ValidScope(scope string) bool {
	if id, ok := WorkOf(scope); ok {
		return len(scope) <= maxScopeBytes && plain(id)
	}
	return ValidPersonalScope(scope)
}

func plain(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}
