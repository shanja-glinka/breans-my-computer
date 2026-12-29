package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

// DeviceAccess is the owner's own word about who may open their computer (IMPL-125, D-227 item 5): the accesses opened by the signature of a
// device the person approved at the computer. The server that sends the commands has no part in it.
type DeviceAccess interface {
	// Allowed reports whether an access from the conversation holds now.
	Allowed(conversationID string) bool
	// AccessUntil returns the live grant's expiry, or zero when access is denied.
	AccessUntil(conversationID string) time.Time
	// WatchAccess cancels stale or shortened grants and returns the unregister function.
	WatchAccess(conversationID string, until time.Time, cancel context.CancelFunc) func()
	// Closed returns the conversations whose access the person took away, until Ended confirms that what ran under it has stopped.
	Closed() []string
	Ended(conversationID string)
	// Handle answers one request about the devices that came through the server.
	Handle(ctx context.Context, in ws1.DevicesRequest) ws1.DevicesReply
}

// devicesTick is how often the attaches are compared with the accesses; input is compared at every frame.
const devicesTick = 2 * time.Second

// UseDevices binds the accesses of the owner's computer before Run. A personal computer without them opens nothing that needs one.
func (m *WorkSessions) UseDevices(a DeviceAccess) { m.devices = a }

// UseAssistantHands includes native assistant processes in the device revocation proof.
func (m *WorkSessions) UseAssistantHands(assistant *AssistantLoops) {
	if assistant != nil {
		m.stopConversationHands = assistant.stopConversationHands
	}
}

// ComputerHome returns the account home used by the human terminal and assistant.
func (m *WorkSessions) ComputerHome() string { return m.cfg.ComputerHome }

// consent returns the refusal of what needs an access from the conversation: empty on a shared host, which has no owner's desktop, and while
// the access holds.
func (m *WorkSessions) consent(conversationID string) string {
	if !m.computerAllowed() || m.devices != nil && devicegrant.ValidConversation(conversationID) && m.devices.Allowed(conversationID) {
		return ""
	}
	return ws1.ReasonDeviceConsent
}

// conversationOf is the conversation of the pane key. claimed is the one a command names: it binds a session that started before the computer
// kept its conversation, and never changes a kept one.
func (m *WorkSessions) conversationOf(key, claimed string) string {
	m.mu.Lock()
	if shell, ok := m.shells[key]; ok {
		if shell.ConversationID == "" && claimed != "" {
			shell.ConversationID = claimed
			m.shells[key] = shell
		}
		m.mu.Unlock()
		return shell.ConversationID
	}
	k := m.keys[key]
	if k == nil {
		m.mu.Unlock()
		return ""
	}
	bound := k.ConversationID == "" && claimed != ""
	if bound {
		k.ConversationID = claimed
	}
	conversation := k.ConversationID
	m.mu.Unlock()
	if bound {
		m.saveKey(k)
	}
	return conversation
}

// commandText reports whether text typed at the prompt of a CLI is a command of the CLI itself and not words for the agent: "!" runs a shell
// line outside any sandbox and "/" changes the CLI, its plugins and hooks included. What nobody sees before the sign does not count: a CLI may
// drop it, as JavaScript drops a byte order mark with the spaces.
func commandText(text string) bool {
	text = strings.TrimLeftFunc(typeable(text), func(r rune) bool { return !unicode.IsGraphic(r) || unicode.IsSpace(r) })
	return strings.HasPrefix(text, "!") || strings.HasPrefix(text, "/")
}

// startConsent is the refusal of a start: full access always needs an access, a sandboxed session only when its first input is a command of
// the CLI. A sandboxed session needs one later, when its terminal is opened.
func (m *WorkSessions) startConsent(args ws1.StartArgs) string {
	if !commandText(args.Context + args.Task) {
		return ""
	}
	return m.consent(args.ConversationID)
}

// inputConsent is the same for a chat message typed into the session k.
func (m *WorkSessions) inputConsent(args ws1.InputArgs, k *keyState) string {
	full := k != nil && m.fullAccess(k.Dir)
	if !full && !commandText(args.Text) {
		return ""
	}
	reason := m.consent(m.conversationOf(args.Key, args.ConversationID))
	if full && reason == "" {
		return "computer_session_denied"
	}
	return reason
}

// handleDevices answers one request about the devices over the terminal link. It works beside the link: writing the list takes the lock of
// its file.
func (m *WorkSessions) handleDevices(ctx context.Context, f ws1.Frame) {
	var in ws1.DevicesRequest
	if m.devices == nil || f.CommandID == "" || json.Unmarshal([]byte(f.Data), &in) != nil {
		return
	}
	takesAway := in.Op == ws1.DevicesClose || in.Op == ws1.DevicesForget
	m.tracked.Go(func() {
		if in.Op == ws1.DevicesOpen {
			// What ran under an access taken away ends first: until then the new one opens nothing.
			m.applyDevices(ctx)
		}
		if takesAway {
			// An access is not taken away in the middle of a look: the look could confirm the end of what it has not seen.
			m.devicesMu.Lock()
		}
		reply := m.devices.Handle(ctx, in)
		if takesAway {
			m.devicesMu.Unlock()
		}
		raw, err := json.Marshal(reply)
		if err != nil {
			return
		}
		m.send(ws1.Frame{Type: ws1.FrameDevices, CommandID: f.CommandID, Data: string(raw)})
		if takesAway {
			m.applyDevices(ctx)
		}
	})
}

// devicesLoop closes the terminals and screens whose access is over, and ends what ran under an access the person took away, also by the
// command in the terminal of the computer.
func (m *WorkSessions) devicesLoop(ctx context.Context) {
	if m.devices == nil || !m.computerAllowed() {
		return
	}
	t := time.NewTicker(devicesTick)
	defer t.Stop()
	for {
		if m.cfg.Runtime != nil {
			m.retireLegacyPanes(ctx, false)
		}
		m.applyDevices(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// applyDevices is one look of devicesLoop. An access that ran out only closes the connections: the work of the agent goes on. One that was
// taken away also stops the sessions with full access and the terminals it opened, and is asked about again at every look until each of them
// is proven stopped.
func (m *WorkSessions) applyDevices(ctx context.Context) {
	m.devicesMu.Lock()
	defer m.devicesMu.Unlock()
	closed := m.devices.Closed()
	attaches, full := m.opened(len(closed) > 0)
	for _, a := range attaches {
		if m.consent(m.conversationOf(a.key, "")) == "" {
			continue
		}
		m.mu.Lock()
		_, current := m.attaches[a.id]
		delete(m.attaches, a.id)
		m.mu.Unlock()
		a.close()
		if current {
			m.send(ws1.Frame{Type: ws1.FrameClosed, AttachID: a.id, Reason: ws1.ReasonDeviceConsent})
		}
	}
	stopped := false
	for _, conversation := range closed {
		ended := true
		if m.stopConversationHands != nil {
			if err := m.stopConversationHands(ctx, conversation, loopv1.HandsAccessClosed); err != nil {
				m.log.WarnContext(ctx, "computer work under a closed access is not proven stopped", slog.Any("error", err))
				ended = false
			}
		}
		for key := range full {
			if !full[key] || m.conversationOf(key, "") != conversation {
				continue
			}
			shell, isShell := m.shellOf(key)
			if err := m.stop(ctx, key); err != nil {
				ended = false
				if !m.notEnded[key] {
					m.log.WarnContext(ctx, "a session of a closed access is not proven stopped; it is stopped again", slog.String("session", key), slog.Any("error", err))
				}
				m.notEnded[key] = true
				continue
			}
			delete(m.notEnded, key)
			if isShell {
				m.forgetShell(key, shell.SessionID)
			}
			stopped = true
		}
		if ended {
			m.devices.Ended(conversation)
		}
	}
	if stopped {
		m.report(ctx)
	}
}

// opened returns the attaches and the sessions with full access, by their keys. With settled a start that asked for the access before it was
// taken away ends first, so its session is among them.
func (m *WorkSessions) opened(settled bool) (attaches []*hostAttach, full map[string]bool) {
	if settled {
		m.launchMu.Lock()
		defer m.launchMu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.attaches {
		attaches = append(attaches, a)
	}
	full = map[string]bool{}
	for key := range m.shells {
		full[key] = true
	}
	for key, k := range m.keys {
		full[key] = full[key] || m.fullAccess(k.Dir)
	}
	return attaches, full
}

// fullAccess reports a session outside any sandbox: it works in the home of the owner.
func (m *WorkSessions) fullAccess(dir string) bool {
	return m.cfg.ComputerHome != "" && dir == m.cfg.ComputerHome
}

// recordOpening writes a session with full access down before its pane starts: a program that ends right after the start finds the session when it
// runs again, and stops it when the person takes the access away.
func (m *WorkSessions) recordOpening(k *keyState) error {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return writeState(filepath.Join(m.keysDir(), k.Key+".json"), k)
}

// dropOpening takes that record back after a start that failed. While the pane is not proven stopped the session stays known.
func (m *WorkSessions) dropOpening(ctx context.Context, k *keyState) {
	if m.key(k.Key) != nil {
		m.persistKey(k.Key) // the former state of the same key
		return
	}
	if m.cfg.Runtime.Stop(ctx, k.Key) == nil {
		m.forget(k.Key)
		return
	}
	m.mu.Lock()
	m.keys[k.Key] = k
	m.mu.Unlock()
}

func (m *WorkSessions) shellOf(key string) (shellState, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.shells[key]
	return s, ok
}
