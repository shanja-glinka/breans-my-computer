package telegramclient

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/gotd/td/tgerr"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestMapRPCErrorVocabulary(t *testing.T) {
	cases := []struct {
		code int
		msg  string
		want error
	}{
		{400, "RANDOM_ID_DUPLICATE", orchestration.ErrTelegramDuplicate},
		{400, "PEER_ID_INVALID", orchestration.ErrTelegramPeerNotFound},
		{400, "USERNAME_NOT_OCCUPIED", orchestration.ErrTelegramPeerNotFound},
		{401, "AUTH_KEY_UNREGISTERED", orchestration.ErrTelegramNotLoggedIn},
		{401, "SESSION_REVOKED", orchestration.ErrTelegramNotLoggedIn},
		{403, "CHAT_WRITE_FORBIDDEN", orchestration.ErrTelegramForbidden},
		{400, "MESSAGE_ID_INVALID", orchestration.ErrTelegramMessageNotFound},
		{400, "SOMETHING_NEW", orchestration.ErrTelegramRPC},
	}
	for _, tc := range cases {
		err := mapRPCError(tgerr.New(tc.code, tc.msg))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.msg, err, tc.want)
		}
	}
}

func TestMapRPCErrorFloodWaitCarriesSeconds(t *testing.T) {
	err := mapRPCError(tgerr.New(420, "FLOOD_WAIT_9"))
	if !errors.Is(err, orchestration.ErrTelegramFloodWait) {
		t.Fatalf("flood wait: want ErrTelegramFloodWait, got %v", err)
	}
	var fw *orchestration.TelegramFloodWaitError
	if !errors.As(err, &fw) || fw.Seconds != 9 {
		t.Fatalf("flood wait seconds: %+v", fw)
	}
}

func TestMapRPCErrorPassesContextAndNilThrough(t *testing.T) {
	if mapRPCError(nil) != nil {
		t.Errorf("nil must stay nil")
	}
	if err := mapRPCError(context.Canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("context canceled must pass through, got %v", err)
	}
	err := mapRPCError(fmt.Errorf("dial failed"))
	if !errors.Is(err, orchestration.ErrTelegramUnavailable) {
		t.Errorf("a transport error is unavailable, got %v", err)
	}
}

func TestMapRPCErrorKeepsNoMessageText(t *testing.T) {
	err := mapRPCError(tgerr.New(400, "SOMETHING_NEW"))
	if err.Error() != "telegram call failed: SOMETHING_NEW" {
		t.Errorf("unexpected text %q", err.Error())
	}
}
