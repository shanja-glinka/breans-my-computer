package variables

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"slices"
	"testing"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

type memoryVault struct {
	key   *ecdh.PrivateKey
	state State
}

func (m *memoryVault) Access(_ context.Context, apply func(*ecdh.PrivateKey, *State) bool) error {
	apply(m.key, &m.state)
	return nil
}

func TestVariableVector(t *testing.T) {
	// Both clients use the same test data, including the repeated-byte fixture keys.
	var fixture struct {
		Input struct {
			ws1.Variable
			DeviceID, HostID, KeyID, Challenge, PublicKey string
		}
		Value, DevicePublicKey, Sealed, Statement, Signature, Remove, RemoveSignature string
	}
	raw, err := os.ReadFile("testdata/vector.json")
	if err != nil || json.Unmarshal(raw, &fixture) != nil {
		t.Fatal("invalid fixture")
	}
	in := fixture.Input
	private, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{1}, 32))
	if err != nil || digest(private.PublicKey().Bytes()) != in.KeyID || base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes()) != in.PublicKey {
		t.Fatal("recipient key mismatch")
	}
	sealed, ok := decode(fixture.Sealed, overhead+MaxValueBytes)
	info := aad(in.HostID, ws1.VariablesSet, in.KeyID, in.Variable)
	text := statement(info, in.DeviceID, in.Challenge, sealed)
	if !ok || string(text) != fixture.Statement || !verify(fixture.DevicePublicKey, fixture.Signature, in.DeviceID, text) {
		t.Fatal("set statement mismatch")
	}
	value, ok := open(private, info, sealed)
	if !ok || string(value) != fixture.Value {
		t.Fatal("value mismatch")
	}
	remove := aad(in.HostID, ws1.VariablesRemove, in.KeyID, ws1.Variable{Name: in.Name, Revision: in.Revision})
	text = statement(remove, in.DeviceID, in.Challenge, nil)
	if string(text) != fixture.Remove || !verify(fixture.DevicePublicKey, fixture.RemoveSignature, in.DeviceID, text) {
		t.Fatal("remove statement mismatch")
	}
}

func TestVariableSignedMutations(t *testing.T) {
	const host = "host-test"
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	vault := &memoryVault{key: key, state: State{Entries: map[string]Entry{}}}
	book := devicetrust.New(devicetrust.Config{Dir: t.TempDir(), HostID: host})
	registry := New(host, book, vault)
	device, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := device.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	public, err := devicegrant.ParseKey(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	req := ws1.VariablesRequest{Op: ws1.VariablesChallenge, DeviceID: public.ID()}
	if out := registry.Handle(ctx, req); out.Refusal != ws1.DevicesRefusedDevice || out.Challenge != "" {
		t.Fatal("unknown device received a challenge")
	}
	book.Handle(ctx, ws1.DevicesRequest{Op: ws1.DevicesApprove, PublicKey: public.String(), Name: "device"})
	if _, err := book.AllowCode(public.Code()); err != nil {
		t.Fatal(err)
	}
	makeRequest := func(op string) ws1.VariablesRequest {
		t.Helper()
		out := registry.Handle(ctx, req)
		if out.Refusal != "" || out.Device != ws1.DeviceApproved || out.Challenge == "" {
			t.Fatal("challenge failed")
		}
		v := ws1.Variable{Name: "TEST_TOKEN", Revision: out.Revision + 1}
		if op == ws1.VariablesSet {
			v.Purpose = "Test"
			v.Kind = "token"
			v.Addresses = []string{"example.test"}
		}
		info := aad(host, op, out.KeyID, v)
		var raw []byte
		if op == ws1.VariablesSet {
			raw, err = seal(key.PublicKey(), info, []byte("synthetic-value"))
			if err != nil {
				t.Fatal(err)
			}
		}
		sum := sha256.Sum256(statement(info, public.ID(), out.Challenge, raw))
		r, s, err := ecdsa.Sign(rand.Reader, device, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		signature := make([]byte, 64)
		r.FillBytes(signature[:32])
		s.FillBytes(signature[32:])
		return ws1.VariablesRequest{Op: op, Name: v.Name, Revision: v.Revision, Kind: v.Kind, Purpose: v.Purpose, Addresses: v.Addresses, KeyID: out.KeyID, DeviceID: public.ID(), Challenge: out.Challenge, Sealed: base64.RawURLEncoding.EncodeToString(raw), Signature: base64.RawURLEncoding.EncodeToString(signature)}
	}
	for _, tamper := range []func(*ws1.VariablesRequest){
		func(v *ws1.VariablesRequest) { v.Name = "OTHER" },
		func(v *ws1.VariablesRequest) { v.Purpose = "Other" },
		func(v *ws1.VariablesRequest) { v.Kind = "secret" },
		func(v *ws1.VariablesRequest) { v.Addresses = []string{"*"} },
		func(v *ws1.VariablesRequest) { v.KeyID = digest(nil) },
		func(v *ws1.VariablesRequest) { v.Sealed = "" },
		func(v *ws1.VariablesRequest) { v.Revision++ },
	} {
		good := makeRequest(ws1.VariablesSet)
		bad := good
		tamper(&bad)
		if out := registry.Handle(ctx, bad); out.Refusal == "" || vault.state.Revision != 0 {
			t.Fatal("tampered write committed")
		}
		if out := registry.Handle(ctx, good); out.Refusal != ws1.DevicesRefusedChallenge {
			t.Fatal("challenge reused after refusal")
		}
	}
	set, stale := makeRequest(ws1.VariablesSet), makeRequest(ws1.VariablesSet)
	out := registry.Handle(ctx, set)
	if out.Refusal != "" || out.Revision != 1 || len(out.Variables) != 1 {
		t.Fatal("valid write rejected")
	}
	if registry.Handle(ctx, stale).Refusal != "revision_conflict" {
		t.Fatal("stale revision accepted")
	}
	if registry.Handle(ctx, set).Refusal != ws1.DevicesRefusedChallenge {
		t.Fatal("replayed write")
	}
	data, _ := json.Marshal(out)
	if bytes.Contains(data, []byte("synthetic-value")) || bytes.Contains(data, []byte(set.Sealed)) {
		t.Fatal("private data in response")
	}
	values, addresses, err := registry.Resolve([]string{set.Name})
	if err != nil || values[set.Name] != "synthetic-value" || !slices.Equal(addresses, set.Addresses) {
		t.Fatal("cannot resolve value")
	}
	bad := makeRequest(ws1.VariablesRemove)
	bad.Signature = ""
	if registry.Handle(ctx, bad).Refusal != ws1.DevicesRefusedSignature {
		t.Fatal("unsigned removal")
	}
	remove := makeRequest(ws1.VariablesRemove)
	if out := registry.Handle(ctx, remove); out.Refusal != "" || out.Revision != 2 || len(out.Variables) != 0 {
		t.Fatal("valid removal failed")
	}
	if registry.Handle(ctx, remove).Refusal != ws1.DevicesRefusedChallenge {
		t.Fatal("replayed removal")
	}
}

func TestVariableNetworkIntersectionAndAuthentication(t *testing.T) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	vault := &memoryVault{key: key, state: State{Entries: map[string]Entry{}}}
	r := New("host", nil, vault)
	for name, allowed := range map[string][]string{"ANY": {"*"}, "ONE": {"a.test", "b.test"}, "TWO": {"b.test", "c.test"}, "NONE": {}} {
		if refusal := r.Set(ws1.Variable{Name: name, Kind: "secret", Purpose: "Example", Addresses: allowed}, []byte("test-value")); refusal != "" {
			t.Fatal(refusal)
		}
	}
	for _, test := range []struct{ names, want []string }{
		{[]string{"ANY"}, []string{"*"}},
		{[]string{"ONE", "TWO", "ANY"}, []string{"b.test"}},
		{[]string{"ANY", "TWO", "ONE"}, []string{"b.test"}},
		{[]string{"NONE", "ONE"}, nil},
		{[]string{"ANY", "NONE"}, nil},
	} {
		values, allowed, err := r.Resolve(test.names)
		if err != nil || len(values) != len(test.names) || !slices.Equal(allowed, test.want) {
			t.Fatal("incorrect intersection")
		}
	}
	entry := vault.state.Entries["ONE"]
	entry.Metadata.Addresses = []string{"*"}
	vault.state.Entries["ONE"] = entry
	for _, names := range [][]string{{"ANY", "ONE"}, {"ANY", "UNKNOWN"}, {"ONE"}, {}, {"ANY", "ANY"}} {
		if values, allowed, err := r.Resolve(names); err == nil || values != nil || allowed != nil {
			t.Fatal("partial or modified selection returned")
		}
	}
}

func TestVariableProtectionFollowsLocalWrites(t *testing.T) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	v := &memoryVault{key: key, state: State{Entries: map[string]Entry{}}}
	cli, worker := New("host", nil, v), New("host", nil, v)
	meta := ws1.Variable{Name: "DEMO", Kind: "token", Purpose: "Example"}
	if cli.Set(meta, []byte("before-start")) != "" {
		t.Fatal("initial write failed")
	}
	var observed []string
	if worker.Protect(func(values map[string]string) { observed = append(observed, values["DEMO"]) }) != nil {
		t.Fatal("initial index failed")
	}
	if cli.Set(meta, []byte("after-start")) != "" {
		t.Fatal("local rotation failed")
	}
	for range 2 {
		revision, list, err := worker.Report()
		if err != nil || revision != 2 || len(list) != 1 || list[0].Name != "DEMO" {
			t.Fatal("missing updated report")
		}
	}
	if !slices.Equal(observed, []string{"before-start", "after-start"}) {
		t.Fatal("the index did not follow each rotation exactly once")
	}
}
