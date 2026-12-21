package serviceauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/event"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

// IdentityEvent is the versioned private owner bridge. A receiver validates
// the route-bound assertion before decoding this body.
type IdentityEvent struct {
	Version    int          `json:"version"`
	Action     string       `json:"action"`
	Recipients []string     `json:"recipients,omitempty"`
	Event      *event.Event `json:"event,omitempty"`
	UserID     string       `json:"userId,omitempty"`
}

// RemoteEventBridge carries Identity admission/profile events to Core's sole
// in-memory broker. Failures are returned to the existing use cases, which
// log post-commit publish failures. CloseUser is synchronous and bounded.
type RemoteEventBridge struct {
	URL    string
	Client *http.Client
	Signer *Signer
}

var (
	_ ports.EventPublisher   = (*RemoteEventBridge)(nil)
	_ ports.UserStreamCloser = (*RemoteEventBridge)(nil)
)

func (b *RemoteEventBridge) send(ctx context.Context, message IdentityEvent) error {
	if b == nil || b.Signer == nil || b.Client == nil {
		return fmt.Errorf("identity event bridge unavailable")
	}
	message.Version = 1
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	assertion, err := b.Signer.Issue(Claims{Audience: CoreAudience, RouteClass: "identity-event", SessionBinding: "identity-owner"})
	if err != nil {
		return err
	}
	// #nosec G704 -- URL comes only from BFF deployment configuration, validated as HTTP with a host by readAddresses, never from a request.
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set(Header, assertion)
	request.Header.Set("Content-Type", "application/json")
	// #nosec G704 -- the configured private service URL is deployment-owned; the signed assertion binds the Core route.
	response, err := b.Client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("identity event owner status %d", response.StatusCode)
	}
	return nil
}

// Publish sends a versioned event to Core in bounded recipient groups and returns the first delivery error.
func (b *RemoteEventBridge) Publish(ctx context.Context, recipients []string, ev event.Event) error {
	for start := 0; start < len(recipients); start += 256 {
		end := min(start+256, len(recipients))
		if err := b.send(ctx, IdentityEvent{Action: "publish", Recipients: recipients[start:end], Event: &ev}); err != nil {
			return err
		}
	}
	return nil
}

// CloseUser asks Core to close the affected user's streams within a short deadline.
func (b *RemoteEventBridge) CloseUser(userID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = b.send(ctx, IdentityEvent{Action: "closeUser", UserID: userID})
}

// IdentityEventHandler is Core's versioned private bridge receiver. A caller
// must wrap it with VerifyHTTP(CoreAudience,"identity-event",...) first.
func IdentityEventHandler(publisher ports.EventPublisher, streams ports.UserStreamCloser) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if claims, ok := FromContext(r.Context()); !ok || claims.Audience != CoreAudience || claims.RouteClass != "identity-event" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var message IdentityEvent
		decoder := json.NewDecoder(io.LimitReader(r.Body, 128<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&message); err != nil || message.Version != 1 {
			http.Error(w, "invalid event", http.StatusBadRequest)
			return
		}
		switch message.Action {
		case "publish":
			if message.Event == nil || len(message.Recipients) < 1 || len(message.Recipients) > 256 {
				http.Error(w, "invalid event", http.StatusBadRequest)
				return
			}
			if slices.Contains(message.Recipients, "") {
				http.Error(w, "invalid recipient", http.StatusBadRequest)
				return
			}
			if err := publisher.Publish(r.Context(), message.Recipients, *message.Event); err != nil {
				http.Error(w, "publish failed", http.StatusBadGateway)
				return
			}
		case "closeUser":
			if message.UserID == "" {
				http.Error(w, "invalid user", http.StatusBadRequest)
				return
			}
			streams.CloseUser(message.UserID)
		default:
			http.Error(w, "invalid action", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
