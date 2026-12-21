package telegramclient

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// refKind is the kind of a peer reference as the caller wrote it.
type refKind int

const (
	refMe refKind = iota + 1
	refUsername
	refUser
	refChat
	refChannel
)

// peerRef is a parsed reference: "me", "@username", or a numeric "user:", "chat:" or "channel:" id.
type peerRef struct {
	kind     refKind
	id       int64
	username string
}

// parsePeerRef reads a peer reference. The username is lower-cased; nothing else is changed.
func parsePeerRef(ref string) (peerRef, error) {
	s := strings.TrimSpace(ref)
	if s == "me" {
		return peerRef{kind: refMe}, nil
	}
	if name, ok := strings.CutPrefix(s, "@"); ok {
		if !validUsername(name) {
			return peerRef{}, errInvalid("peer username")
		}
		return peerRef{kind: refUsername, username: strings.ToLower(name)}, nil
	}
	kind, num, ok := strings.Cut(s, ":")
	if !ok || num == "" || num[0] < '1' || num[0] > '9' {
		return peerRef{}, errInvalid("peer reference")
	}
	id, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return peerRef{}, errInvalid("peer reference")
	}
	p := peerRef{id: id}
	switch kind {
	case "user":
		p.kind = refUser
	case "chat":
		p.kind = refChat
	case "channel":
		p.kind = refChannel
	default:
		return peerRef{}, errInvalid("peer reference")
	}
	return p, nil
}

// validUsername accepts a Telegram username: 4 to 32 ASCII letters, digits and underscores, starting with a letter.
func validUsername(name string) bool {
	if len(name) < 4 || len(name) > 32 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		case c == '_' && i > 0:
		default:
			return false
		}
	}
	return true
}

// canonical returns the "user:<id>", "chat:<id>" or "channel:<id>" form of a numeric reference, or "" for other kinds.
func (p peerRef) canonical() string {
	switch p.kind {
	case refUser:
		return fmt.Sprintf("user:%d", p.id)
	case refChat:
		return fmt.Sprintf("chat:%d", p.id)
	case refChannel:
		return fmt.Sprintf("channel:%d", p.id)
	}
	return ""
}

// peerRefOf returns the canonical reference of a Telegram peer.
func peerRefOf(p tg.PeerClass) (string, bool) {
	switch v := p.(type) {
	case *tg.PeerUser:
		return fmt.Sprintf("user:%d", v.UserID), true
	case *tg.PeerChat:
		return fmt.Sprintf("chat:%d", v.ChatID), true
	case *tg.PeerChannel:
		return fmt.Sprintf("channel:%d", v.ChannelID), true
	}
	return "", false
}

// kindOfRef guesses the kind of a canonical reference when the cache knows nothing more about it.
func kindOfRef(ref string) orchestration.TelegramPeerKind {
	switch {
	case strings.HasPrefix(ref, "user:"):
		return orchestration.TelegramPeerUser
	case strings.HasPrefix(ref, "chat:"):
		return orchestration.TelegramPeerGroup
	}
	return orchestration.TelegramPeerChannel
}

// displayName joins the first and last name of a user, falling back to the username.
func displayName(u *tg.User) string {
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" {
		return u.Username
	}
	return name
}

// peerOfUser describes a user as a port peer.
func peerOfUser(u *tg.User) orchestration.TelegramPeer {
	return orchestration.TelegramPeer{
		Ref:      fmt.Sprintf("user:%d", u.ID),
		Kind:     orchestration.TelegramPeerUser,
		ID:       u.ID,
		Title:    displayName(u),
		Username: u.Username,
		Self:     u.Self,
	}
}

// peerCache remembers the access hashes and names of the peers the session has seen. It lives in
// memory: after a restart a reference is looked up again through the dialogs.
type peerCache struct {
	mu     sync.Mutex
	inputs map[string]tg.InputPeerClass
	meta   map[string]orchestration.TelegramPeer
	byName map[string]string
	// changed is called after a change to the cache; the peer store uses it to schedule a save.
	changed func()
}

// newPeerCache returns an empty cache.
func newPeerCache() *peerCache {
	return &peerCache{
		inputs: map[string]tg.InputPeerClass{},
		meta:   map[string]orchestration.TelegramPeer{},
		byName: map[string]string{},
	}
}

// absorb records the users and chats of an answer.
func (p *peerCache) absorb(users []tg.UserClass, chats []tg.ChatClass) {
	for _, u := range users {
		if user, ok := u.(*tg.User); ok {
			p.putUser(user)
		}
	}
	for _, ch := range chats {
		p.putChat(ch)
	}
}

// putUser records a user; a minimal user carries no usable access hash, so only its name is kept.
func (p *peerCache) putUser(u *tg.User) {
	peer := peerOfUser(u)
	var in tg.InputPeerClass
	if !u.Min {
		in = &tg.InputPeerUser{UserID: u.ID, AccessHash: u.AccessHash}
	}
	p.store(peer, in)
}

// putChat records a chat, channel or a forbidden one of either kind.
func (p *peerCache) putChat(ch tg.ChatClass) {
	switch c := ch.(type) {
	case *tg.Chat:
		p.store(orchestration.TelegramPeer{
			Ref: fmt.Sprintf("chat:%d", c.ID), Kind: orchestration.TelegramPeerGroup, ID: c.ID, Title: c.Title,
		}, &tg.InputPeerChat{ChatID: c.ID})
	case *tg.ChatForbidden:
		p.store(orchestration.TelegramPeer{
			Ref: fmt.Sprintf("chat:%d", c.ID), Kind: orchestration.TelegramPeerGroup, ID: c.ID, Title: c.Title,
		}, nil)
	case *tg.Channel:
		var in tg.InputPeerClass
		if !c.Min {
			in = &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}
		}
		p.store(orchestration.TelegramPeer{
			Ref: fmt.Sprintf("channel:%d", c.ID), Kind: channelKind(c.Broadcast), ID: c.ID,
			Title: c.Title, Username: c.Username,
		}, in)
	case *tg.ChannelForbidden:
		p.store(orchestration.TelegramPeer{
			Ref: fmt.Sprintf("channel:%d", c.ID), Kind: channelKind(c.Broadcast), ID: c.ID, Title: c.Title,
		}, nil)
	}
}

// channelKind returns the kind of a channel: broadcast channels are channels, the rest are groups.
func channelKind(broadcast bool) orchestration.TelegramPeerKind {
	if broadcast {
		return orchestration.TelegramPeerChannel
	}
	return orchestration.TelegramPeerGroup
}

// store saves the name and, when given, the input form of a peer, then reports the change.
func (p *peerCache) store(peer orchestration.TelegramPeer, in tg.InputPeerClass) {
	p.mu.Lock()
	p.meta[peer.Ref] = peer
	if peer.Username != "" {
		p.byName[strings.ToLower(peer.Username)] = peer.Ref
	}
	if in != nil {
		p.inputs[peer.Ref] = in
	}
	p.mu.Unlock()
	if p.changed != nil {
		p.changed()
	}
}

// lookup returns the input form and the name of a canonical reference. It reports false when the
// access hash is unknown, because Telegram then refuses the peer.
func (p *peerCache) lookup(ref string) (tg.InputPeerClass, orchestration.TelegramPeer, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	in, ok := p.inputs[ref]
	if !ok {
		return nil, orchestration.TelegramPeer{}, false
	}
	peer, ok := p.meta[ref]
	if !ok {
		peer = orchestration.TelegramPeer{Ref: ref, Kind: kindOfRef(ref)}
	}
	return in, peer, true
}

// peer returns the name of a canonical reference when it is known.
func (p *peerCache) peer(ref string) (orchestration.TelegramPeer, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	peer, ok := p.meta[ref]
	return peer, ok
}

// refByUsername returns the canonical reference of a username when it is known.
func (p *peerCache) refByUsername(name string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ref, ok := p.byName[strings.ToLower(name)]
	return ref, ok
}

// dialogOffset is the position after which the next page of dialogs starts.
type dialogOffset struct {
	date  int
	msgID int
	ref   string
}

// encodeOffset packs the top message date and id of the last dialog of a page, and its peer.
func encodeOffset(date, msgID int, ref string) string {
	return fmt.Sprintf("%d|%d|%s", date, msgID, ref)
}

// decodeOffset reads a token made by encodeOffset.
func decodeOffset(token string) (dialogOffset, error) {
	parts := strings.SplitN(token, "|", 3)
	if len(parts) != 3 {
		return dialogOffset{}, errInvalid("dialog offset token")
	}
	date, err := strconv.Atoi(parts[0])
	if err != nil {
		return dialogOffset{}, errInvalid("dialog offset token")
	}
	msgID, err := strconv.Atoi(parts[1])
	if err != nil {
		return dialogOffset{}, errInvalid("dialog offset token")
	}
	pr, err := parsePeerRef(parts[2])
	if err != nil || pr.canonical() == "" {
		return dialogOffset{}, errInvalid("dialog offset token")
	}
	return dialogOffset{date: date, msgID: msgID, ref: pr.canonical()}, nil
}
