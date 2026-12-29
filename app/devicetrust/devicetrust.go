// Package devicetrust keeps, on the owner's computer, the devices the person approved there and the accesses those devices opened (IMPL-125,
// D-227 item 5). The list is a file of this computer: the server reads it to show it and can only take away from it. Every check reads the
// file again, so a device forgotten by the command in the terminal loses its access while the program runs.
package devicetrust

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

// Bounds of the requests a server may make the person see.
const (
	maxDevices  = 20
	maxPending  = 5
	maxAccesses = 50
	// pendingFor is how long a request waits for the person.
	pendingFor = 10 * time.Minute
	// refusedFor is how long a device the person refused is not asked about again.
	refusedFor = 10 * time.Minute
	// dialogsPerHour bounds the windows that ended without an approval; after them the command in the terminal is left.
	dialogsPerHour = 3
	// dialogFor is how long one window stays open.
	dialogFor = 5 * time.Minute
	// challengeFor is how long a one-time challenge can be signed.
	challengeFor  = 2 * time.Minute
	maxChallenges = 64
	// clockSlack is how far the clock of the computer may step back before its open accesses are over.
	clockSlack = time.Minute
	fileName   = "devices.json"
)

// Errors of the commands in the terminal.
var (
	ErrNotFound = errors.New("devicetrust: no such device")
	errFull     = errors.New("devicetrust: too many devices")
	errClosing  = errors.New("devicetrust: the former session is still stopping")
)

// Dialog shows the person at the computer the name and the code of a device and returns their choice.
type Dialog interface {
	// Ask returns an error when the window cannot be shown or nobody answered.
	Ask(ctx context.Context, name, code string) (allowed bool, err error)
}

// Device is one approved device.
type Device struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	PublicKey  string    `json:"publicKey"`
	ApprovedAt time.Time `json:"approvedAt"`
	LastUsedAt time.Time `json:"lastUsedAt,omitzero"`
}

// Request is one device that waits for the person.
type Request struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	PublicKey string    `json:"publicKey"`
	Until     time.Time `json:"until"`
}

type access struct {
	ConversationID string    `json:"conversationId"`
	DeviceID       string    `json:"deviceId"`
	Opened         time.Time `json:"opened"`
	Until          time.Time `json:"until"`
	// Closed marks an access the person took away: it opens nothing, and the running program still has to end what it opened.
	Closed bool `json:"closed,omitempty"`
	// Over marks an access that ran out: a clock set back does not open it again. It is kept until the next access of the conversation, because
	// the agent may still work under it, and a device the person forgets takes that with it.
	Over bool `json:"over,omitempty"`
}

func (a access) open(now time.Time) bool {
	return !a.Closed && !a.Over && now.Before(a.Until) && now.After(a.Opened.Add(-clockSlack))
}

type state struct {
	// HostID is the registration the list belongs to: a computer connected again starts with an empty one.
	HostID  string    `json:"hostId"`
	Devices []Device  `json:"devices"`
	Pending []Request `json:"pending,omitempty"`
	Access  []access  `json:"access,omitempty"`
}

type challenge struct {
	purpose string
	device  string
	until   time.Time
}

// Config configures [New].
type Config struct {
	// Dir is the private state directory of the program.
	Dir string
	// HostID is the registration of this computer; every signature names it.
	HostID string
	// Dialog shows the window of an approval; nil leaves the command in the terminal.
	Dialog Dialog
	// Now is the clock of the computer.
	Now func() time.Time
	Log *slog.Logger
}

// Book is the list of devices of this computer. It is safe for concurrent use, and several processes may share its file.
type Book struct {
	cfg  Config
	path string

	runsMu sync.Mutex
	runs   map[*variableRun]struct{}

	mu         sync.Mutex
	challenges map[string]challenge
	refused    map[string]time.Time
	dialogs    []time.Time
	asking     string
}

// New returns the book of the state directory cfg.Dir.
func New(cfg Config) *Book {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Book{cfg: cfg, path: filepath.Join(cfg.Dir, fileName), challenges: map[string]challenge{}, refused: map[string]time.Time{}}
}

// read returns the list as it is now; a missing file is an empty list, and so is the list of an earlier registration.
func (b *Book) read() (state, error) {
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, fs.ErrNotExist) {
		return state{HostID: b.cfg.HostID}, nil
	}
	if err != nil {
		return state{}, err
	}
	var s state
	if err := json.Unmarshal(raw, &s); err != nil {
		return state{}, err
	}
	if s.HostID != b.cfg.HostID {
		return state{HostID: b.cfg.HostID}, nil
	}
	return s, nil
}

// change applies fn to the list under the lock of the file and writes it whole. An error of fn writes nothing.
func (b *Book) change(fn func(*state, time.Time) error) error {
	return b.locked(func(s *state, now time.Time) error {
		if err := fn(s, now); err != nil {
			return err
		}
		return b.saveGrants(s)
	})
}

// locked keeps approvals and revocations serialized with operations that rely on them.
func (b *Book) locked(fn func(*state, time.Time) error) error {
	if err := os.MkdirAll(b.cfg.Dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(b.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }() // closing releases the lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	s, err := b.read()
	if err != nil {
		return err
	}
	now := b.cfg.Now()
	s.Pending = slices.DeleteFunc(s.Pending, func(r Request) bool { return !now.Before(r.Until) })
	for i := range s.Access {
		s.Access[i].Over = !s.Access[i].open(now)
	}
	return fn(&s, now)
}

func (b *Book) save(s *state) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(b.cfg.Dir, fileName+".*") // 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(raw)
	err = errors.Join(err, tmp.Sync(), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), b.path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// Allowed reports whether the conversation has a live device grant.
func (b *Book) Allowed(conversationID string) bool {
	return !b.AccessUntil(conversationID).IsZero()
}

// AccessUntil returns the expiry of the live grant from an approved device.
// Missing, expired or unreadable grants return the zero time.
func (b *Book) AccessUntil(conversationID string) time.Time {
	s, err := b.read()
	if err != nil {
		b.cfg.Log.Warn("the list of approved devices is not readable; nothing opens by it", slog.Any("error", err))
		return time.Time{}
	}
	now := b.cfg.Now()
	for _, a := range s.Access {
		if a.ConversationID == conversationID && a.open(now) && slices.ContainsFunc(s.Devices, func(d Device) bool { return d.ID == a.DeviceID }) {
			return a.Until
		}
	}
	return time.Time{}
}

// Closed returns the conversations whose access the person took away. Each stays in the answer, also after a restart, until [Book.Ended] says
// that what ran under it has stopped.
func (b *Book) Closed() []string {
	s, err := b.read()
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range s.Access {
		if a.Closed && !slices.Contains(out, a.ConversationID) {
			out = append(out, a.ConversationID)
		}
	}
	return out
}

// Ended forgets the accesses the person took away in the conversation: everything that ran under them is proven stopped.
func (b *Book) Ended(conversationID string) {
	if err := b.change(func(s *state, _ time.Time) error {
		s.Access = slices.DeleteFunc(s.Access, func(a access) bool { return a.Closed && a.ConversationID == conversationID })
		return nil
	}); err != nil {
		b.cfg.Log.Warn("a closed access is not forgotten; what it opened is ended again", slog.Any("error", err))
	}
}

// Devices lists the approved devices and the ones that wait, for the command in the terminal.
func (b *Book) Devices() (approved []Device, waiting []Request, err error) {
	s, err := b.read()
	if err != nil {
		return nil, nil, err
	}
	now := b.cfg.Now()
	return s.Devices, slices.DeleteFunc(s.Pending, func(r Request) bool { return !now.Before(r.Until) }), nil
}

// AllowCode approves the waiting device whose code the person typed at the computer.
func (b *Book) AllowCode(code string) (Device, error) {
	var out Device
	err := b.change(func(s *state, now time.Time) error {
		for _, r := range s.Pending {
			if key, err := devicegrant.ParseKey(r.PublicKey); err == nil && devicegrant.SameCode(code, key.Code()) {
				var err error
				out, err = approve(s, r, now)
				return err
			}
		}
		return ErrNotFound
	})
	return out, err
}

// approve moves a request into the approved devices.
func approve(s *state, r Request, now time.Time) (Device, error) {
	s.Pending = slices.DeleteFunc(s.Pending, func(p Request) bool { return p.ID == r.ID })
	if i := slices.IndexFunc(s.Devices, func(d Device) bool { return d.ID == r.ID }); i >= 0 {
		return s.Devices[i], nil
	}
	if len(s.Devices) >= maxDevices {
		return Device{}, errFull
	}
	d := Device{ID: r.ID, Name: r.Name, PublicKey: r.PublicKey, ApprovedAt: now.UTC().Truncate(time.Second)}
	s.Devices = append(s.Devices, d)
	return d, nil
}

// Forget removes the device id with the accesses it opened.
func (b *Book) Forget(id string) error {
	return b.change(func(s *state, _ time.Time) error {
		n := len(s.Devices)
		s.Devices = slices.DeleteFunc(s.Devices, func(d Device) bool { return d.ID == id })
		if len(s.Devices) == n {
			return ErrNotFound
		}
		for i := range s.Access {
			s.Access[i].Closed = s.Access[i].Closed || s.Access[i].DeviceID == id
		}
		return nil
	})
}

// Handle answers one request that came through the server.
func (b *Book) Handle(ctx context.Context, in ws1.DevicesRequest) ws1.DevicesReply {
	refusal, made := "", ""
	switch in.Op {
	case ws1.DevicesStatus:
	case ws1.DevicesApprove:
		in.DeviceID, refusal = b.ask(ctx, in)
	case ws1.DevicesChallenge:
		made, refusal = b.challenge(in.DeviceID, ws1.DevicesChallenge)
	case ws1.DevicesOpen:
		refusal = b.open(in)
	case ws1.DevicesClose:
		refusal = stored(b.change(func(s *state, _ time.Time) error {
			for i := range s.Access {
				s.Access[i].Closed = s.Access[i].Closed || s.Access[i].ConversationID == in.ConversationID
			}
			return nil
		}))
	case ws1.DevicesForget:
		if err := b.Forget(in.DeviceID); err != nil && !errors.Is(err, ErrNotFound) {
			refusal = ws1.DevicesRefusedStore
		}
	default:
		refusal = ws1.DevicesRefusedInvalid
	}
	out := b.view(in.DeviceID)
	out.Challenge = made
	if refusal != "" {
		out.Refusal = refusal
	}
	return out
}

func stored(err error) string {
	if err != nil {
		return ws1.DevicesRefusedStore
	}
	return ""
}

// view is the answer without an operation: the list, the open accesses and the state of the device id.
func (b *Book) view(id string) ws1.DevicesReply {
	out := ws1.DevicesReply{Device: ws1.DeviceUnknown, Devices: []ws1.ApprovedDevice{}, Access: []ws1.OpenAccess{}}
	s, err := b.read()
	if err != nil {
		out.Refusal = ws1.DevicesRefusedStore
		return out
	}
	now := b.cfg.Now()
	for _, d := range s.Devices {
		shown := ws1.ApprovedDevice{ID: d.ID, Name: d.Name, ApprovedAt: d.ApprovedAt.UTC().Format(time.RFC3339)}
		if !d.LastUsedAt.IsZero() {
			shown.LastUsedAt = d.LastUsedAt.UTC().Format(time.RFC3339)
		}
		out.Devices = append(out.Devices, shown)
		if d.ID == id {
			out.Device = ws1.DeviceApproved
		}
	}
	for _, a := range s.Access {
		if a.open(now) {
			out.Access = append(out.Access, ws1.OpenAccess{ConversationID: a.ConversationID, DeviceID: a.DeviceID, SecondsLeft: int64(a.Until.Sub(now) / time.Second)})
		}
	}
	if out.Device == ws1.DeviceApproved {
		out.OtherDevicePending = slices.ContainsFunc(s.Pending, func(r Request) bool {
			return r.ID != id && now.Before(r.Until)
		})
		return out
	}
	if id == "" {
		return out
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case slices.ContainsFunc(s.Pending, func(r Request) bool { return r.ID == id && now.Before(r.Until) }):
		out.Device, out.Dialog = ws1.DeviceWaiting, b.asking == id
	case now.Before(b.refused[id]):
		out.Device = ws1.DeviceRefused
	}
	return out
}

// ask records that a device waits for the person and opens the window when one may be opened: one at a time, a few per hour, and never
// again for a device just refused. Without a window the request still waits for the command in the terminal.
func (b *Book) ask(ctx context.Context, in ws1.DevicesRequest) (id, refusal string) {
	key, err := devicegrant.ParseKey(in.PublicKey)
	if err != nil {
		return "", ws1.DevicesRefusedInvalid
	}
	id = key.ID()
	now := b.cfg.Now()
	b.mu.Lock()
	refused := now.Before(b.refused[id])
	b.mu.Unlock()
	if refused {
		return id, ""
	}
	request := Request{ID: id, Name: devicegrant.CleanName(in.Name), PublicKey: key.String(), Until: now.Add(pendingFor).UTC()}
	fresh := false
	err = b.change(func(s *state, _ time.Time) error {
		if slices.ContainsFunc(s.Devices, func(d Device) bool { return d.ID == id }) || slices.ContainsFunc(s.Pending, func(r Request) bool { return r.ID == id }) {
			return nil
		}
		if len(s.Pending) >= maxPending {
			return errFull
		}
		s.Pending, fresh = append(s.Pending, request), true
		return nil
	})
	switch {
	case errors.Is(err, errFull):
		return id, ws1.DevicesRefusedLimit
	case err != nil:
		return id, ws1.DevicesRefusedStore
	case !fresh || b.cfg.Dialog == nil || !b.mayAsk(id, now):
		return id, ""
	}
	// The window outlives the request that opened it and ends with its own time.
	window, cancel := context.WithTimeout(context.WithoutCancel(ctx), dialogFor)
	go func() {
		defer cancel()
		b.window(window, request, key.Code())
	}()
	return id, ""
}

// mayAsk takes the one window and its place in the hourly bound.
func (b *Book) mayAsk(id string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dialogs = slices.DeleteFunc(b.dialogs, func(at time.Time) bool { return now.Sub(at) >= time.Hour })
	if b.asking != "" || len(b.dialogs) >= dialogsPerHour {
		return false
	}
	b.asking, b.dialogs = id, append(b.dialogs, now)
	return true
}

func (b *Book) window(ctx context.Context, r Request, code string) {
	allowed, err := b.cfg.Dialog.Ask(ctx, r.Name, code)
	switch {
	case err != nil:
		// Nobody answered, or this computer shows no windows: the request still waits for the command in the terminal.
		b.cfg.Log.InfoContext(ctx, "the window about a new device ended without an answer", slog.Any("error", err))
	case allowed:
		err = b.change(func(s *state, now time.Time) error { _, err := approve(s, r, now); return err })
		if err != nil {
			b.cfg.Log.WarnContext(ctx, "an approved device is not saved", slog.Any("error", err))
		}
	default:
		err = b.change(func(s *state, _ time.Time) error {
			s.Pending = slices.DeleteFunc(s.Pending, func(p Request) bool { return p.ID == r.ID })
			return nil
		})
		if err != nil {
			b.cfg.Log.WarnContext(ctx, "a refused device is not saved", slog.Any("error", err))
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asking = ""
	if err == nil && allowed {
		b.dialogs = nil
	}
	if err == nil && !allowed {
		b.refused[r.ID] = b.cfg.Now().Add(refusedFor)
	}
}

// challenge gives an approved device something to sign once. The challenges live in memory: after a restart the device asks again.
func (b *Book) challenge(id, purpose string) (text, refusal string) {
	s, err := b.read()
	if err != nil {
		return "", ws1.DevicesRefusedStore
	}
	if !slices.ContainsFunc(s.Devices, func(d Device) bool { return d.ID == id }) {
		return "", ws1.DevicesRefusedDevice
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", ws1.DevicesRefusedStore
	}
	text = base64.RawURLEncoding.EncodeToString(raw)
	now := b.cfg.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, c := range b.challenges {
		if !now.Before(c.until) {
			delete(b.challenges, k)
		}
	}
	if len(b.challenges) >= maxChallenges {
		return "", ws1.DevicesRefusedLimit
	}
	b.challenges[text] = challenge{purpose: purpose, device: id, until: now.Add(challengeFor)}
	return text, ""
}

// open opens the access a signature names. The challenge is spent by the first attempt, whatever comes of it.
func (b *Book) open(in ws1.DevicesRequest) (refusal string) {
	if !b.consume(in.Challenge, in.DeviceID, ws1.DevicesChallenge) {
		return ws1.DevicesRefusedChallenge
	}
	if in.TTLSeconds < 1 || in.TTLSeconds > int64(devicegrant.MaxTTL/time.Second) {
		return ws1.DevicesRefusedInvalid
	}
	statement := devicegrant.Statement{
		HostID: b.cfg.HostID, ConversationID: in.ConversationID, TTL: time.Duration(in.TTLSeconds) * time.Second, Challenge: in.Challenge,
	}
	if _, err := statement.Bytes(); err != nil {
		return ws1.DevicesRefusedInvalid
	}
	err := b.locked(func(s *state, now time.Time) error {
		i := slices.IndexFunc(s.Devices, func(d Device) bool { return d.ID == in.DeviceID })
		if i < 0 {
			refusal = ws1.DevicesRefusedDevice
			return ErrNotFound
		}
		key, err := devicegrant.ParseKey(s.Devices[i].PublicKey)
		if err != nil || !key.Verify(statement, in.Signature) {
			refusal = ws1.DevicesRefusedSignature
			return ErrNotFound
		}
		here := func(a access) bool { return a.ConversationID == in.ConversationID }
		if slices.ContainsFunc(s.Access, func(a access) bool { return a.Closed && here(a) }) {
			// A new access never takes over a session the person has just ended.
			refusal = ws1.DevicesRefusedStopping
			return errClosing
		}
		s.Access = slices.DeleteFunc(s.Access, here)
		holds := 0
		for _, a := range s.Access {
			if a.open(now) {
				holds++
			}
		}
		if holds >= maxAccesses {
			refusal = ws1.DevicesRefusedLimit
			return errFull
		}
		until := now.Add(statement.TTL).UTC()
		s.Access = append(s.Access, access{ConversationID: in.ConversationID, DeviceID: in.DeviceID, Opened: now.UTC(), Until: until})
		s.Devices[i].LastUsedAt = now.UTC().Truncate(time.Second)
		return b.saveGrants(s)
	})
	if refusal != "" {
		return refusal
	}
	return stored(err)
}
