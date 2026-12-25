package telegramclient

import (
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/telegram/auth/qrlogin"
)

// TestValidLoginIDTakesTheHandleOfAWindow accepts the handles a window keeps (the client's 32 hex digits, an assistant's id) and refuses
// anything that is not an id (IMPL-084 9.12).
func TestValidLoginIDTakesTheHandleOfAWindow(t *testing.T) {
	for _, id := range []string{"0123456789abcdef0123456789abcdef", "login-1", "A_b-9"} {
		if !ValidLoginID(id) {
			t.Errorf("%q refused", id)
		}
	}
	for _, id := range []string{"", strings.Repeat("a", 65), "a b", "a/b", "тг"} {
		if ValidLoginID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}

// TestLoginTokenURLHasNoPadding draws the link as Telegram's own apps do: base64url without the trailing "=".
func TestLoginTokenURLHasNoPadding(t *testing.T) {
	got := loginTokenURL(qrlogin.NewToken([]byte{1, 2, 3, 4}, int(time.Now().Unix())))
	if got != "tg://login?token=AQIDBA" {
		t.Fatalf("link = %q", got)
	}
}
