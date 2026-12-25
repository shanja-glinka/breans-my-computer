package attachment

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strconv"
	"time"
)

// ErrUnauthorized reports that a fetch token did not verify: unknown or
// mismatched secret, run, media or expiry, or an already-expired token.
// The cases are deliberately indistinguishable so that a probing caller
// learns nothing about which part was wrong (block C requirement: a
// foreign media id or an expired token both fail closed).
var ErrUnauthorized = errors.New("attachment: fetch token is invalid or expired")

// SignFetch derives the short-lived token that authorizes one executor fetch
// of mediaID's content for exactly runID, valid until expiresAt. secret is
// the shared ATTACHMENT_FETCH_KEY of the private fetch route; nothing about a token is stored — [VerifyFetch] recomputes and
// compares it.
func SignFetch(secret, runID, mediaID string, expiresAt time.Time) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(runID))
	mac.Write([]byte{0})
	mac.Write([]byte(mediaID))
	mac.Write([]byte{0})
	mac.Write([]byte(strconv.FormatInt(expiresAt.UnixMilli(), 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyFetch reports [ErrUnauthorized] unless token authorizes runID to
// fetch mediaID before expiresAt, as of now. An empty secret or token
// always fails closed rather than comparing against an empty signature.
func VerifyFetch(secret, token, runID, mediaID string, expiresAt, now time.Time) error {
	if secret == "" || token == "" {
		return ErrUnauthorized
	}
	if !now.Before(expiresAt) {
		return ErrUnauthorized
	}
	expected := SignFetch(secret, runID, mediaID, expiresAt)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(token)) != 1 {
		return ErrUnauthorized
	}
	return nil
}
