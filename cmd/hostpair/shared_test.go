package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/sharedv1"
)

func writeTicket(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ticket.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSharedTicketAcceptsOnlyCompleteVersionedTickets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"complete", `{"v":1,"id":"00000000-0000-4000-8000-000000000009","hostId":"worker-0000000000000009","token":"t","expiresAt":"2026-10-12T10:00:00Z"}`, true},
		{"unknown_version", `{"v":99,"id":"x","hostId":"worker-0000000000000009","token":"t"}`, false},
		{"missing_token", `{"v":1,"id":"x","hostId":"worker-0000000000000009"}`, false},
		{"missing_host", `{"v":1,"id":"x","token":"t"}`, false},
		{"not_json", `token=t`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := readSharedTicket(writeTicket(t, tc.body))
			if (err == nil) != tc.ok {
				t.Fatalf("err=%v want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestProveSharedWorkerVerifiesOnOrchestrator(t *testing.T) {
	t.Parallel()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	created := sharedv1.CreateResponse{ID: "00000000-0000-4000-8000-0000000000aa", HostID: "worker-0000000000000003", Token: "one-time-token"}
	in, err := proveSharedWorker(created, public, private)
	if err != nil {
		t.Fatal(err)
	}
	// The server checks the same domain-separated proof over the received fields.
	check := orch.SharedEnrollment{ChallengeID: in.ChallengeID, Token: in.Token, HostID: in.HostID, PublicKey: in.PublicKey, Signature: in.Signature}
	if !check.Proves() {
		t.Fatal("client proof does not verify with the server's enrollment rule")
	}
	if in.HostID != created.HostID || in.Token != created.Token || in.ChallengeID != created.ID {
		t.Fatalf("proof names %#v instead of the created worker", in)
	}
}

func TestProveSharedWorkerRefusesForeignKey(t *testing.T) {
	t.Parallel()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proveSharedWorker(sharedv1.CreateResponse{HostID: "worker-0000000000000004"}, public, other); err == nil {
		t.Fatal("a public key that does not match the private key was accepted")
	}
}
