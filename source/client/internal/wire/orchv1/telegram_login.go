package orchv1

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// TelegramLoginRoute is the host route pattern that takes the QR login pushes of one computer (IMPL-084 phase 3 D6); the host route class
// is the one of the host's signed channel.
const TelegramLoginRoute = wire.MachinePathPrefix + "hosts/{host}/telegram:login"

// TelegramLoginHostPathFormat is formatted with the host id of the signing computer.
const TelegramLoginHostPathFormat = wire.MachinePathPrefix + "hosts/%s/telegram:login"

// TelegramLoginHostPath returns the route on which a host pushes the state of its QR logins.
func TelegramLoginHostPath(hostID string) string {
	return fmt.Sprintf(TelegramLoginHostPathFormat, hostID)
}

// TelegramLoginPath is Messenger's internal route that holds the logins of an owner's computers. Orchestrator calls it on the task route.
const TelegramLoginPath = wire.MachinePathPrefix + "telegram:login"

// TelegramLoginStartPath is Orchestrator's route on which Messenger asks to start the QR login of a window again on a computer of the owner
// («Get a new code», IMPL-084 9.12); the route class is RouteClass and only Messenger may call it.
const TelegramLoginStartPath = wire.MachinePathPrefix + "telegram:login:start"

// The refusals of a start: no computer of the owner is on the line, or the owner has no computer.
const (
	TelegramLoginRefusalComputerOffline = "computer_offline"
	TelegramLoginRefusalComputerMissing = "computer_missing"
)

// TelegramLoginStart asks Orchestrator to start the login LoginID again for the owner; ConversationID names the chat of the window, whose
// assistant's computer is chosen first.
type TelegramLoginStart struct {
	wire.Header
	OwnerID        string `json:"ownerId"`
	ConversationID string `json:"conversationId"`
	LoginID        string `json:"loginId"`
}

// ValidTelegramLoginID reports whether id is a login handle a window may carry: 1 to MaxTelegramLoginIDBytes latin letters, digits, "_" or "-".
func ValidTelegramLoginID(id string) bool {
	if id == "" || len(id) > MaxTelegramLoginIDBytes {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// TelegramLoginStarted answers a start: the host the command was queued for, or the refusal (TelegramLoginRefusal*) and no host.
type TelegramLoginStarted struct {
	wire.Header
	HostID  string `json:"hostId,omitempty"`
	Refusal string `json:"refusal,omitempty"`
}

// The phases of a QR login, as the host's Telegram client names them. Only waiting_scan carries a token, and only password_needed takes a password.
const (
	// TelegramLoginWaitingScan is the phase of a login whose QR code can be scanned.
	TelegramLoginWaitingScan = "waiting_scan"
	// TelegramLoginPasswordNeeded is the phase of a login that waits for the two-step password.
	TelegramLoginPasswordNeeded = "password_needed"
	// TelegramLoginDone is the terminal phase of a login whose session is authorized.
	TelegramLoginDone = "done"
	// TelegramLoginFailed is the terminal phase of a login that ended with an error.
	TelegramLoginFailed = "failed"
	// TelegramLoginExpired is the terminal phase of a login whose window ended before the code was accepted.
	TelegramLoginExpired = "expired"
)

// Bounds of a login push. A longer value is refused before it reaches Messenger.
const (
	// MaxTelegramLoginIDBytes bounds the handle of a login.
	MaxTelegramLoginIDBytes = 64
	// MaxTelegramLoginCodeBytes bounds the reason code of a failed login.
	MaxTelegramLoginCodeBytes = 128
	// MaxTelegramLoginTokenBytes bounds the tg:// link of a QR code.
	MaxTelegramLoginTokenBytes = 512
	// MaxTelegramPasswordBytes bounds the two-step password the owner gives for a login.
	MaxTelegramPasswordBytes = 1024
	// MaxTelegramPasswordHintBytes bounds the hint of the two-step password (Telegram keeps it shorter).
	MaxTelegramPasswordHintBytes = 256
)

// TelegramLoginState is the state of one QR login. Token is the tg://login link of the QR code; it is set only while Phase is
// waiting_scan. The token lives in memory on the path and is never stored or logged. Hint is the hint the owner set in Telegram for the
// two-step password; it is sent only while Phase is password_needed, so the window can remind the owner which password Telegram wants.
type TelegramLoginState struct {
	LoginID string `json:"loginId"`
	Phase   string `json:"phase"`
	Code    string `json:"code,omitempty"`
	Token   string `json:"token,omitempty"`
	Hint    string `json:"hint,omitempty"`
}

// TelegramLoginPush is the state a host pushes to Orchestrator every two seconds while the login is not terminal.
type TelegramLoginPush struct {
	wire.Header
	TelegramLoginState
}

// TelegramLoginRelay is the state Orchestrator relays to Messenger with the owner and the host it resolved for the signing computer.
type TelegramLoginRelay struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	HostID  string `json:"hostId"`
	TelegramLoginState
}

// TelegramLoginReply answers a login push. Password is the two-step password the owner gave for the login, handed over once; it is
// empty when none waits.
type TelegramLoginReply struct {
	wire.Header
	Password string `json:"password,omitempty"`
}

// Validate checks the bounds and the shape of a login state without reading the token or the code into an error.
func (s TelegramLoginState) Validate() error {
	if !validTelegramLoginID(s.LoginID) {
		return wire.NewError(wire.CodeInvalidRequest, "loginId is not a valid login id")
	}
	if !telegramLoginPhase(s.Phase) {
		return wire.NewError(wire.CodeInvalidRequest, "phase is not a telegram login phase")
	}
	if len(s.Code) > MaxTelegramLoginCodeBytes {
		return wire.NewError(wire.CodeInvalidRequest, "code is too long")
	}
	if len(s.Hint) > MaxTelegramPasswordHintBytes || (s.Hint != "" && s.Phase != TelegramLoginPasswordNeeded) {
		return wire.NewError(wire.CodeInvalidRequest, "hint is sent only while the login waits for the password, and is bounded")
	}
	if s.Phase == TelegramLoginWaitingScan {
		if s.Token == "" || len(s.Token) > MaxTelegramLoginTokenBytes {
			return wire.NewError(wire.CodeInvalidRequest, "token is required while the login waits for the scan")
		}
		return nil
	}
	if s.Token != "" {
		return wire.NewError(wire.CodeInvalidRequest, "token is sent only while the login waits for the scan")
	}
	return nil
}

// validTelegramLoginID accepts the handle of a login: latin letters, digits, "_" and "-", at most MaxTelegramLoginIDBytes bytes.
func validTelegramLoginID(id string) bool {
	if id == "" || len(id) > MaxTelegramLoginIDBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// telegramLoginPhase reports whether phase is one of the phases of a QR login.
func telegramLoginPhase(phase string) bool {
	switch phase {
	case TelegramLoginWaitingScan, TelegramLoginPasswordNeeded, TelegramLoginDone, TelegramLoginFailed, TelegramLoginExpired:
		return true
	}
	return false
}
