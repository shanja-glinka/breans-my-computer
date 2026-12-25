package telegramclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gotd/td/tgerr"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// mapRPCError converts an error of a Telegram call into the port's error vocabulary. Nil and context
// errors pass through unchanged. An error without a Telegram type is reported as unavailable. A
// Telegram error keeps only its type name, never the text of the call.
func mapRPCError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return &orchestration.TelegramFloodWaitError{Seconds: int(d / time.Second)}
	}
	rpc, ok := tgerr.As(err)
	if !ok {
		return fmt.Errorf("%w: %w", orchestration.ErrTelegramUnavailable, err)
	}
	return mapRPCType(rpc.Type)
}

// mapRPCType maps a Telegram error type, such as PEER_ID_INVALID, to the port's sentinel errors.
func mapRPCType(typ string) error {
	switch typ {
	case "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED", "SESSION_EXPIRED",
		"USER_DEACTIVATED", "USER_DEACTIVATED_BAN":
		return orchestration.ErrTelegramNotLoggedIn
	case "PEER_ID_INVALID", "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID", "CHANNEL_INVALID",
		"CHAT_ID_INVALID", "USER_ID_INVALID":
		return orchestration.ErrTelegramPeerNotFound
	case "MESSAGE_ID_INVALID", "MSG_ID_INVALID":
		return orchestration.ErrTelegramMessageNotFound
	case "CHAT_WRITE_FORBIDDEN", "CHAT_SEND_PLAIN_FORBIDDEN", "CHAT_SEND_MEDIA_FORBIDDEN",
		"CHAT_SEND_STICKERS_FORBIDDEN", "USER_BANNED_IN_CHANNEL", "CHANNEL_PRIVATE",
		"USER_NOT_PARTICIPANT", "CHAT_ADMIN_REQUIRED", "RIGHT_FORBIDDEN":
		return orchestration.ErrTelegramForbidden
	case "RANDOM_ID_DUPLICATE":
		return orchestration.ErrTelegramDuplicate
	}
	return fmt.Errorf("%w: %s", orchestration.ErrTelegramRPC, typ)
}

// errInvalid reports a request that misses a field or holds a malformed one.
func errInvalid(what string) error {
	return fmt.Errorf("%w: %s", orchestration.ErrTelegramInvalidInput, what)
}
