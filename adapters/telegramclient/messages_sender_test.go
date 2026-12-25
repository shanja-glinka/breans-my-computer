package telegramclient

import (
	"testing"

	"github.com/gotd/td/tg"
)

// An incoming message of a personal chat carries no sender: the other person of the chat wrote it, and the message names them.
func TestIncomingPersonalMessageNamesTheOtherPerson(t *testing.T) {
	cn := &conn{}
	users := []tg.UserClass{&tg.User{ID: 42, FirstName: "Andrea", LastName: "P"}}
	in := cn.messageOf(msgHead{id: 1, peer: &tg.PeerUser{UserID: 42}}, users)
	if in.FromRef != "user:42" || in.FromName != "Andrea P" {
		t.Fatalf("incoming: from %q %q", in.FromRef, in.FromName)
	}
	out := cn.messageOf(msgHead{id: 2, peer: &tg.PeerUser{UserID: 42}, out: true}, users)
	if out.FromRef != "" {
		t.Fatalf("outgoing without a sender must not take the peer: %q", out.FromRef)
	}
}
