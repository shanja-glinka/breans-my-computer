// Package variables manages a paired computer's sealed variables. Only Resolve
// returns values, directly to the local command runner.
package variables

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"
)

// Entry holds an encrypted value and its authenticated metadata.
type Entry struct {
	Metadata ws1.Variable
	Sealed   []byte
}

// State is saved atomically, including after the last removal.
type State struct {
	Revision int
	Entries  map[string]Entry
}

// Vault serializes the CLI and worker. Returning true commits the transaction.
type Vault interface {
	Access(context.Context, func(*ecdh.PrivateKey, *State) bool) error
}

// Registry handles local writes and approved device operations.
type Registry struct {
	host    string
	book    *devicetrust.Book
	vault   Vault
	protect func(map[string]string)
	indexMu sync.Mutex
	indexed int
}

// New binds a registry to one registration. A nil book permits only local operations.
func New(host string, book *devicetrust.Book, vault Vault) *Registry {
	return &Registry{host: host, book: book, vault: vault}
}

func (s *State) list() []ws1.Variable {
	items := make([]ws1.Variable, 0, len(s.Entries))
	for _, entry := range s.Entries {
		v := entry.Metadata
		v.Addresses = slices.Clone(v.Addresses)
		items = append(items, v)
	}
	slices.SortFunc(items, func(a, b ws1.Variable) int { return strings.Compare(a.Name, b.Name) })
	return items
}

// Protect installs an in-memory fingerprint sink before the first turn.
// Only the local process sees plaintext, including when a CLI write is detected.
func (r *Registry) Protect(add func(map[string]string)) error {
	r.protect = add
	_, _, err := r.Report()
	return err
}

// The vault serializes this cursor with writes from the CLI and approved devices.
func (r *Registry) index(key *ecdh.PrivateKey, s *State) bool {
	r.indexMu.Lock()
	defer r.indexMu.Unlock()
	if r.protect == nil || r.indexed == s.Revision {
		return true
	}
	id := digest(key.PublicKey().Bytes())
	for name, entry := range s.Entries {
		if entry.Metadata.Revision <= r.indexed && s.Revision > r.indexed {
			continue
		}
		plain, ok := open(key, aad(r.host, ws1.VariablesSet, id, entry.Metadata), entry.Sealed)
		if !ok {
			return false
		}
		r.protect(map[string]string{name: string(plain)})
		clear(plain)
	}
	r.indexed = s.Revision
	return true
}

// Report returns the committed revision and public metadata from one snapshot.
func (r *Registry) Report() (int, []ws1.Variable, error) {
	var revision int
	var items []ws1.Variable
	var indexed bool
	err := r.vault.Access(context.Background(), func(key *ecdh.PrivateKey, s *State) bool {
		indexed = r.index(key, s)
		revision, items = s.Revision, s.list()
		return false
	})
	if err != nil {
		return 0, nil, err
	}
	if !indexed {
		return 0, nil, errors.New("variable unavailable")
	}
	return revision, items, nil
}

// List returns only public metadata.
func (r *Registry) List() ([]ws1.Variable, error) {
	_, items, err := r.Report()
	return items, err
}

// Resolve opens exactly the requested entries or fails the whole operation.
// Every variable must permit the destination. An empty intersection denies all.
func (r *Registry) Resolve(names []string) (values map[string]string, addresses []string, err error) {
	if len(names) == 0 || len(names) > ws1.MaxVariables {
		return nil, nil, errors.New("invalid variable selection")
	}
	values = make(map[string]string, len(names))
	addresses = []string{"*"}
	err = r.vault.Access(context.Background(), func(key *ecdh.PrivateKey, s *State) bool {
		keyID := digest(key.PublicKey().Bytes())
		for _, name := range names {
			entry, ok := s.Entries[name]
			v := entry.Metadata
			if !ok || v.Name != name || !v.Valid() {
				return false
			}
			value, ok := open(key, aad(r.host, ws1.VariablesSet, keyID, v), entry.Sealed)
			if !ok {
				return false
			}
			values[name] = string(value)
			clear(value)
			addresses = intersect(addresses, v.Addresses)
		}
		return false
	})
	if err != nil || len(values) != len(names) {
		clear(values)
		return nil, nil, errors.New("variable unavailable")
	}
	return values, addresses, nil
}

func intersect(a, b []string) []string {
	if len(a) == 1 && a[0] == "*" {
		return slices.Clone(b)
	}
	if len(b) == 1 && b[0] == "*" {
		return a
	}
	return slices.DeleteFunc(a, func(name string) bool { return !slices.Contains(b, name) })
}

// Handle serves the relay. The signing key is looked up again on every write.
func (r *Registry) Handle(ctx context.Context, in ws1.VariablesRequest) ws1.VariablesReply {
	if r.book == nil || ctx.Err() != nil {
		return ws1.VariablesReply{Refusal: ws1.DevicesRefusedStore}
	}
	var out ws1.VariablesReply
	switch in.Op {
	case ws1.VariablesStatus, ws1.VariablesChallenge:
		view := r.book.Handle(ctx, ws1.DevicesRequest{Op: ws1.DevicesStatus, DeviceID: in.DeviceID})
		out.Device, out.Refusal = view.Device, view.Refusal
		if in.Op == ws1.VariablesChallenge && out.Refusal == "" {
			out.Challenge, out.Refusal = r.book.VariableChallenge(in.DeviceID)
		}
		if out.Refusal == "" {
			out.Refusal = r.access(ctx, in, nil, "", &out)
		}
	case ws1.VariablesSet, ws1.VariablesRemove:
		out.Refusal = r.book.WithVariableDevice(r.host, in.DeviceID, in.Challenge, func(public string) string {
			out.Device = ws1.DeviceApproved
			if public == "" || ctx.Err() != nil {
				return ws1.DevicesRefusedStore
			}
			return r.access(ctx, in, nil, public, &out)
		})
	default:
		out.Refusal = ws1.DevicesRefusedInvalid
	}
	return out
}

// Set saves one value entered locally. It never accepts a signature from the relay.
func (r *Registry) Set(v ws1.Variable, value []byte) string {
	if !validValue(value) {
		return ws1.DevicesRefusedInvalid
	}
	return r.access(context.Background(), ws1.VariablesRequest{Op: ws1.VariablesSet, Name: v.Name, Kind: v.Kind, Purpose: v.Purpose, Addresses: v.Addresses}, value, "", &ws1.VariablesReply{})
}

// Remove deletes an entry by name from the local terminal.
func (r *Registry) Remove(name string) string {
	return r.access(context.Background(), ws1.VariablesRequest{Op: ws1.VariablesRemove, Name: name}, nil, "", &ws1.VariablesReply{})
}

func (r *Registry) access(ctx context.Context, in ws1.VariablesRequest, value []byte, public string, out *ws1.VariablesReply) string {
	var refusal string
	err := r.vault.Access(ctx, func(key *ecdh.PrivateKey, s *State) bool {
		if ctx.Err() != nil {
			refusal = ws1.DevicesRefusedStore
			return false
		}
		raw := key.PublicKey().Bytes()
		out.KeyID, out.PublicKey = digest(raw), base64.RawURLEncoding.EncodeToString(raw)
		write := in.Op == ws1.VariablesSet || in.Op == ws1.VariablesRemove
		if write {
			if public == "" {
				in.KeyID, in.Revision = out.KeyID, s.Revision+1
			}
			switch {
			case in.KeyID != out.KeyID:
				refusal = "key_changed"
			case in.Revision != s.Revision+1 || in.Revision > math.MaxInt32:
				refusal = "revision_conflict"
			default:
				refusal = r.change(key, s, in, value, public)
			}
		}
		out.Revision, out.Variables = s.Revision, s.list()
		return write && refusal == ""
	})
	if err != nil {
		*out = ws1.VariablesReply{}
		return ws1.DevicesRefusedStore
	}
	return refusal
}

func (r *Registry) change(key *ecdh.PrivateKey, s *State, in ws1.VariablesRequest, value []byte, public string) string {
	old, exists := s.Entries[in.Name]
	now := time.Now().UTC().Format(time.RFC3339)
	v := ws1.Variable{Name: in.Name, Purpose: in.Purpose, Kind: in.Kind, Addresses: slices.Clone(in.Addresses), Revision: in.Revision, CreatedAt: now, UpdatedAt: now}
	if exists {
		v.CreatedAt = old.Metadata.CreatedAt
	}
	if in.Op == ws1.VariablesRemove {
		if !exists || in.Kind != "" || in.Purpose != "" || len(in.Addresses) != 0 || in.Sealed != "" {
			return ws1.DevicesRefusedInvalid
		}
	} else if !v.Valid() || !exists && len(s.Entries) >= ws1.MaxVariables {
		return ws1.DevicesRefusedInvalid
	}
	info := aad(r.host, in.Op, in.KeyID, v)
	sealed, ok := decode(in.Sealed, overhead+MaxValueBytes)
	if !ok {
		return ws1.DevicesRefusedInvalid
	}
	if public != "" && !verify(public, in.Signature, in.DeviceID, statement(info, in.DeviceID, in.Challenge, sealed)) {
		return ws1.DevicesRefusedSignature
	}
	if in.Op == ws1.VariablesRemove {
		delete(s.Entries, in.Name)
	} else {
		if public == "" {
			var err error
			sealed, err = seal(key.PublicKey(), info, value)
			if err != nil {
				return ws1.DevicesRefusedStore
			}
		} else {
			plain, valid := open(key, info, sealed)
			if valid && r.protect != nil {
				r.protect(map[string]string{v.Name: string(plain)})
			}
			clear(plain)
			if !valid {
				return ws1.DevicesRefusedInvalid
			}
		}
		s.Entries[in.Name] = Entry{Metadata: v, Sealed: sealed}
	}
	s.Revision = in.Revision
	return ""
}
