package serviceauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/requestauth"
)

const (
	// Header is the service-only actor assertion carrier.
	Header = requestauth.Header
	// ActorKeyHeader is the stable, non-authorizing router dedup carrier.
	ActorKeyHeader = requestauth.ActorKeyHeader
	// Issuer is the only accepted BFF assertion issuer.
	Issuer = "breans.bff"
	// CoreAudience protects the Core owner's private routes.
	CoreAudience = requestauth.CoreAudience
	// IdentityAudience protects the Identity owner's private routes.
	IdentityAudience = requestauth.IdentityAudience
	// MessengerAudience protects the Messenger owner's private routes. BFF
	// signs it with a separate key (BFF_MESSENGER_SERVICE_KEY) so that one
	// owner's key never yields assertions for another.
	MessengerAudience = requestauth.MessengerAudience
)

// ErrInvalidAssertion marks an absent, malformed, expired or misrouted
// service assertion; it is never translated into guest access.
var ErrInvalidAssertion = errors.New("invalid service assertion")

type claimsKey struct{}

// Claims is the immutable user/access snapshot resolved once by BFF before
// router planning. SessionBinding is a non-authorizing pseudonym. SessionID
// may be set only for the Identity GraphQL audience to bind sign-out.
type Claims struct {
	Version        int    `json:"v"`
	Issuer         string `json:"iss"`
	Audience       string `json:"aud"`
	RouteClass     string `json:"route"`
	ActorID        string `json:"actorId,omitempty"`
	Email          string `json:"email,omitempty"`
	DisplayName    string `json:"displayName,omitempty"`
	AvatarURL      string `json:"avatarUrl,omitempty"`
	AvatarMediaID  string `json:"avatarMediaId,omitempty"`
	Admission      string `json:"admission,omitempty"`
	Role           string `json:"role,omitempty"`
	UserVersion    string `json:"userVersion,omitempty"`
	SessionBinding string `json:"sessionBinding"`
	SessionID      string `json:"sessionId,omitempty"`
	// PasscodeSet reports that the user has a passcode for private chats (D-154).
	PasscodeSet bool `json:"passcodeSet,omitempty"`
	// PrivateUntil is when the private-chat unlock of this sign-in session ends, in unix seconds; 0 is locked
	// (D-154). It never enters SessionBinding (IMPL-072-2 design F14).
	PrivateUntil int64 `json:"privateUntil,omitempty"`
	IssuedAt     int64 `json:"iat"`
	ExpiresAt    int64 `json:"exp"`
}

// Signer issues and checks v1 private assertions with a shared service key.
// One key must be provisioned to BFF and the intended owner only.
type Signer struct {
	key []byte
	now func() time.Time
}

// StableKey pseudonymizes every response-affecting access field plus the
// opaque session binding before Cosmo constructs its inbound dedup key. It
// excludes issuance timestamps and is never an authorization credential.
func (s *Signer) StableKey(c Claims) string {
	return s.snapshotKey(c, true)
}

func (s *Signer) snapshotKey(c Claims, private bool) string {
	fields := []string{
		c.ActorID, c.Email, c.DisplayName, c.AvatarURL,
		c.AvatarMediaID, c.Admission, c.Role, c.UserVersion, c.SessionID,
	}
	if private && (c.PasscodeSet || c.PrivateUntil != 0) {
		fields = append(fields, strconv.FormatBool(c.PasscodeSet), strconv.FormatBool(c.PrivateUntil > s.now().Unix()), strconv.FormatInt(c.PrivateUntil, 10))
	}

	stable, _ := json.Marshal(fields)
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte("breans-dedup-v1:"))
	_, _ = mac.Write(stable)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// NewSigner rejects weak service keys. Callers obtain the key from runtime
// secret configuration, never from an HTTP request.
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < 32 {
		return nil, ErrInvalidAssertion
	}
	return &Signer{key: append([]byte(nil), key...), now: time.Now}, nil
}

// Issue signs an immutable snapshot for one audience and route class. TTL is
// fixed at 60 seconds; only Identity GraphQL may carry a logout session ID.
func (s *Signer) Issue(claims Claims) (string, error) {
	if claims.Audience != CoreAudience && claims.Audience != IdentityAudience && claims.Audience != MessengerAudience {
		return "", ErrInvalidAssertion
	}
	if !validRoute(claims.Audience, claims.RouteClass) || claims.SessionBinding == "" ||
		(claims.SessionID != "" && (claims.Audience != IdentityAudience || claims.RouteClass != "graphql")) {
		return "", ErrInvalidAssertion
	}
	claims.Version, claims.Issuer = 1, Issuer
	now := s.now()
	claims.IssuedAt = now.Unix()
	claims.ExpiresAt = now.Add(time.Minute).Unix()
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Verify checks signature, age, audience and intended private route. A valid
// signed guest is allowed to reach public owner fields; private fields decide
// their own access. SessionID is rejected on every Core route.
func (s *Signer) Verify(assertion, audience, routeClass string) (Claims, error) {
	parts := strings.Split(assertion, ".")
	if len(parts) != 2 {
		return Claims{}, ErrInvalidAssertion
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(payload) > 4096 {
		return Claims{}, ErrInvalidAssertion
	}
	provided, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrInvalidAssertion
	}
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return Claims{}, ErrInvalidAssertion
	}
	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Claims{}, ErrInvalidAssertion
	}
	now := s.now().Unix()
	if claims.Version != 1 || claims.Issuer != Issuer || claims.Audience != audience ||
		claims.RouteClass != routeClass || !validRoute(audience, routeClass) || claims.SessionBinding == "" ||
		claims.ExpiresAt < now || claims.IssuedAt > now+5 || claims.ExpiresAt-claims.IssuedAt > 60 ||
		(claims.SessionID != "" && (audience != IdentityAudience || routeClass != "graphql")) {
		return Claims{}, ErrInvalidAssertion
	}
	if _, err := claims.Actor(); err != nil {
		return Claims{}, ErrInvalidAssertion
	}
	return claims, nil
}

func validRoute(audience, route string) bool {
	if audience == IdentityAudience {
		return route == "graphql"
	}
	if audience == CoreAudience {
		return route == "graphql" || route == "media" || route == "events" || route == "identity-event" || route == "ops_shared_worker_password"
	}
	if audience == MessengerAudience {
		return route == "graphql" || route == "events" || route == "calls" || route == "call-notes" || route == "call-ring"
	}
	return false
}

// VerifyHTTP requires one signed service assertion before serving a private
// route. It removes all transport authority headers and browser credentials
// from the handler request; downstream code reads only verified claims.
func (s *Signer) VerifyHTTP(audience, routeClass string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, err := s.Verify(r.Header.Get(Header), audience, routeClass)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		actor, err := claims.Actor()
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), claimsKey{}, claims)
		ctx = requestauth.WithVerified(ctx, requestauth.Verified[user.User]{
			Actor: actor, Audience: claims.Audience, RouteClass: claims.RouteClass,
			SessionID: claims.SessionID, SessionBinding: claims.SessionBinding,
		})
		clone := r.Clone(ctx)
		clone.Header.Del(Header)
		clone.Header.Del(ActorKeyHeader)
		clone.Header.Del("Cookie")
		clone.Header.Del("Authorization")
		next.ServeHTTP(w, clone)
	})
}

// FromContext returns only claims installed by VerifyHTTP.
func FromContext(ctx context.Context) (Claims, bool) {
	claims, ok := ctx.Value(claimsKey{}).(Claims)
	return claims, ok
}

// Actor constructs a domain user from a verified immutable snapshot. An
// assertion for a guest maps to the zero user; invalid status or role fails.
func (c Claims) Actor() (user.User, error) {
	if c.ActorID == "" {
		if c.UserVersion != "" || c.Admission != "" || c.Role != "" {
			return user.User{}, ErrInvalidAssertion
		}
		return user.User{}, nil
	}
	version, err := strconv.ParseInt(c.UserVersion, 10, 64)
	if err != nil || version < 1 {
		return user.User{}, ErrInvalidAssertion
	}
	status, err := user.ParseStatus(c.Admission)
	if err != nil {
		return user.User{}, ErrInvalidAssertion
	}
	role, err := user.ParseRole(c.Role)
	if err != nil {
		return user.User{}, ErrInvalidAssertion
	}
	return user.User{
		ID: c.ActorID, Email: c.Email, DisplayName: c.DisplayName,
		AvatarURL: c.AvatarURL, AvatarMediaID: c.AvatarMediaID,
		Status: status, Role: role, Version: version, PasscodeSet: c.PasscodeSet, PrivateUntil: c.PrivateUntil,
	}, nil
}

// StableActorKey pseudonymizes the resolved domain snapshot and opaque session
// before routing. It uses the same canonical access fields as StableKey.
func (s *Signer) StableActorKey(actor user.User, sessionID string) string {
	return s.StableKey(actorClaims(actor, sessionID))
}

// IssueActor binds the resolved domain snapshot to a private owner route.
// Core never receives the browser session token.
func (s *Signer) IssueActor(actor user.User, sessionID, audience, route string) (string, error) {
	claims := actorClaims(actor, sessionID)
	claims.SessionBinding = s.snapshotKey(claims, false)
	claims.Audience, claims.RouteClass = audience, route
	if audience != IdentityAudience {
		claims.SessionID = ""
	}
	return s.Issue(claims)
}

func actorClaims(actor user.User, sessionID string) Claims {
	version := ""
	if actor.ID != "" {
		version = strconv.FormatInt(actor.Version, 10)
	}
	return Claims{
		ActorID: actor.ID, Email: actor.Email, DisplayName: actor.DisplayName,
		AvatarURL: actor.AvatarURL, AvatarMediaID: actor.AvatarMediaID,
		Admission: string(actor.Status), Role: string(actor.Role), UserVersion: version,
		SessionID: sessionID, PasscodeSet: actor.PasscodeSet, PrivateUntil: actor.PrivateUntil,
	}
}
