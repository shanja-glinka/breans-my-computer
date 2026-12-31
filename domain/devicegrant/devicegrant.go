// Package devicegrant holds the rules by which the owner's computer obeys the person and not the server (IMPL-125, D-227 item 5): what a
// device of the person signs, how the signature is checked and how a short code names the key of a device. The computer alone applies
// them; the server only carries the bytes and can neither sign nor change what was signed.
package devicegrant

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Bounds of an access.
const (
	// MaxTTL is the longest access one signature opens (D-227 item 5).
	MaxTTL = 12 * time.Hour
	// MinTTL is the shortest one: anything less would close before the person sees the terminal.
	MinTTL = time.Minute
	// MaxNameRunes bounds the name of a device in a dialog and in lists.
	MaxNameRunes = 40
	// pointBytes is the size of an uncompressed P-256 point.
	pointBytes = 65
	// signatureBytes is the size of a signature: r and s, 32 bytes each, as WebCrypto writes it.
	signatureBytes = 64
	// codeRounds stretches the code: a server that wants a key of its own with the same code has to repeat all of them for every key it
	// tries. A device computes the code once.
	codeRounds = 1 << 15
	// codeSymbols is the length of a code without its dash: 50 bits. A device keeps its key for years, so a server may search for a look-alike
	// long before the person approves the device on one more computer.
	codeSymbols = 10
	// codeBytes is how much of the hash the symbols are taken from.
	codeBytes = 7
)

// ErrInvalid reports a malformed key or statement.
var ErrInvalid = errors.New("devicegrant: invalid")

var (
	idPattern        = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	challengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
)

// codeAlphabet is Crockford's: no I, L, O and U, which are read as other symbols.
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// ValidConversation reports whether id can name the conversation of an access.
func ValidConversation(id string) bool { return idPattern.MatchString(id) }

// Key is the public key of one device: an uncompressed P-256 point.
type Key struct {
	raw    []byte
	public *ecdsa.PublicKey
}

// ParseKey reads the base64url text of an uncompressed P-256 point; a point off the curve is refused.
func ParseKey(text string) (Key, error) {
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(raw) != pointBytes {
		return Key{}, ErrInvalid
	}
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		return Key{}, ErrInvalid
	}
	return Key{raw: raw, public: public}, nil
}

// String is the text [ParseKey] reads.
func (k Key) String() string { return base64.RawURLEncoding.EncodeToString(k.raw) }

// ID names the device: the SHA-256 of its key, in hexadecimal digits.
func (k Key) ID() string {
	sum := sha256.Sum256(k.raw)
	return hex.EncodeToString(sum[:])
}

// ValidID reports whether id can be the ID of a key.
func ValidID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == sha256.Size && strings.ToLower(id) == id
}

// Code is the short code of the key, "K7QF2-M9XBD". The device computes it from its own key and the computer from the key that arrived,
// so a server that put another key in between shows another code.
func (k Key) Code() string {
	sum := sha256.Sum256(append([]byte("breans-device-code/v1\n"), k.raw...))
	for range codeRounds {
		sum = sha256.Sum256(sum[:])
	}
	n := new(big.Int).SetBytes(sum[:codeBytes])
	out := make([]byte, 0, codeSymbols+1)
	for i := range codeSymbols {
		if i == codeSymbols/2 {
			out = append(out, '-')
		}
		shift := uint(8*codeBytes - 5*(i+1))
		out = append(out, codeAlphabet[new(big.Int).Rsh(n, shift).Uint64()&31])
	}
	return string(out)
}

// SameCode compares a code a person typed with code, whatever its case, spaces and dash.
func SameCode(typed, code string) bool {
	return cleanCode(typed) != "" && cleanCode(typed) == cleanCode(code)
}

func cleanCode(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		switch r = unicode.ToUpper(r); r {
		case 'O':
			return '0'
		case 'I', 'L':
			return '1'
		}
		return r
	}, s)
}

// Statement is what a device signs: this computer, full access from one conversation, for how long and against which one-time challenge. Full
// access is the agent without a sandbox, the terminal and the screen: a terminal alone already gives the rest.
type Statement struct {
	HostID         string
	ConversationID string
	TTL            time.Duration
	Challenge      string
}

// Bytes is the exact text that is signed; every field stands on its own line and none can hold a line break.
func (s Statement) Bytes() ([]byte, error) {
	if !idPattern.MatchString(s.HostID) || !ValidConversation(s.ConversationID) || s.TTL < MinTTL || s.TTL > MaxTTL || s.TTL%time.Second != 0 || !challengePattern.MatchString(s.Challenge) {
		return nil, ErrInvalid
	}
	return []byte(strings.Join([]string{
		"breans-computer-access/v1", "computer:" + s.HostID, "action:full_access", "conversation:" + s.ConversationID,
		"seconds:" + strconv.FormatInt(int64(s.TTL/time.Second), 10), "challenge:" + s.Challenge,
	}, "\n")), nil
}

// Decision is what an approved device signs to answer for the person about a device that waits (D-279): this computer, the answer, the key
// it is about and a one-time challenge. Its first line differs from the one of an access, so neither signature is good for the other.
type Decision struct {
	HostID string
	// DeviceID is the ID of the key that waits.
	DeviceID  string
	Allow     bool
	Challenge string
}

// Bytes is the exact text that is signed.
func (d Decision) Bytes() ([]byte, error) {
	if !idPattern.MatchString(d.HostID) || !ValidID(d.DeviceID) || !challengePattern.MatchString(d.Challenge) {
		return nil, ErrInvalid
	}
	action := "refuse_device"
	if d.Allow {
		action = "approve_device"
	}
	return []byte(strings.Join([]string{
		"breans-device-approval/v1", "computer:" + d.HostID, "action:" + action, "device:" + d.DeviceID, "challenge:" + d.Challenge,
	}, "\n")), nil
}

// Signed is a text a device signs.
type Signed interface{ Bytes() ([]byte, error) }

// Verify reports whether signature, the base64url text of r and s, is the signature of k over s.
func (k Key) Verify(s Signed, signature string) bool {
	text, err := s.Bytes()
	if err != nil || k.public == nil {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || len(raw) != signatureBytes {
		return false
	}
	sum := sha256.Sum256(text)
	return ecdsa.Verify(k.public, sum[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}

// CleanName makes the name a device gave itself safe to show in a dialog: one line of letters, digits and plain punctuation, bounded. The
// name is only a hint for the person; the code is what they compare.
func CleanName(name string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.Join(strings.Fields(name), " ") {
		if n == MaxNameRunes {
			break
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" .,-_()'’", r) {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
