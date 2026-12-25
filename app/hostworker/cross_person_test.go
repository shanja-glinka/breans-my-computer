package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// versionedCLI reports a chosen binary version; it must never be spawned by a refused run. It keeps the
// turn of its last Run, so a test can check the deny profile flags an accepted run carries.
type versionedCLI struct {
	l       *link
	version string
	turn    ports.Turn
}

func (c *versionedCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", CLIVersion: c.version, BinaryDigest: "x"}, nil
}

func (c *versionedCLI) Run(_ context.Context, turn ports.Turn, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.turn = turn
	c.l.log("spawn")
	return ports.TurnResult{}, errors.New("unexpected spawn")
}

// personalEnvelope is a cross-person run on the machine host-p: its requester is not the budget owner.
func personalEnvelope() ports.Envelope {
	env := envelope()
	env.Authority.PersonalHostID, env.Authority.PersonalWorkerGeneration = "host-p", 1
	// The canonical synthetic route of the machine: only runs on it are gated (see orch.CrossPersonRun).
	env.SelectedRoute.ConnectionID, env.Authority.AllowedRoutes[0].ConnectionID = "personal:host-p", "personal:host-p"
	return env
}

func hostWith(t *testing.T, l *link, c *versionedCLI, cross map[string]bool) *hostworker.Worker {
	t.Helper()
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond, CrossPerson: cross,
		Executors:   map[string]ports.CLIExecutor{"codex": c},
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestHostRefusesCrossPersonRunUnsentWithoutAnnouncedProfile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version string
		cross   map[string]bool
	}{
		{name: "host does not apply the profile", version: "0.161.0"},
		{name: "binary is outside the supported range", version: "1.0.0", cross: map[string]bool{"codex": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := &link{}
			hostWith(t, l, &versionedCLI{l: l, version: tc.version}, tc.cross).Handle(context.Background(), personalEnvelope())
			if got := kinds(l); slices.Contains(got, "spawn") || slices.Contains(got, "dispatching") {
				t.Fatalf("a refused run reached the ack or the CLI: %v", got)
			}
			if len(l.receipts) != 1 || l.receipts[0].Kind != orch.ReceiptNoSend || receiptCode(t, l.receipts[0]) != "resource_unavailable" {
				t.Fatalf("receipts %+v, want one no_send resource_unavailable", l.receipts)
			}
		})
	}
}

func TestHostNeverRefusesOwnRunForMissingCapabilityAndAppliesProfile(t *testing.T) {
	t.Parallel()
	env := personalEnvelope()
	env.Authority.RequesterID = env.Authority.BudgetOwnerID
	l := &link{}
	c := &versionedCLI{l: l, version: "0.200.0"}
	hostWith(t, l, c, nil).Handle(context.Background(), env)
	for _, r := range l.receipts {
		if r.Kind == orch.ReceiptNoSend && receiptCode(t, r) == "resource_unavailable" {
			t.Fatalf("the owner's own run was refused for a missing capability: %+v", l.receipts)
		}
	}
	if !slices.Contains(kinds(l), "spawn") {
		t.Fatalf("the owner's own run did not reach the CLI: %v", kinds(l))
	}
	if !c.turn.ProfileRequired || c.turn.CrossPerson {
		t.Fatalf("turn flags ProfileRequired=%v CrossPerson=%v, want true and false", c.turn.ProfileRequired, c.turn.CrossPerson)
	}
}

func TestHostHandsAnnouncedCrossPersonRunTheProfileFlags(t *testing.T) {
	t.Parallel()
	l := &link{}
	c := &versionedCLI{l: l, version: "0.161.0"}
	hostWith(t, l, c, map[string]bool{"codex": true}).Handle(context.Background(), personalEnvelope())
	if !slices.Contains(kinds(l), "spawn") {
		t.Fatalf("an announced cross-person run did not reach the CLI: %v", kinds(l))
	}
	if !c.turn.ProfileRequired || !c.turn.CrossPerson {
		t.Fatalf("turn flags ProfileRequired=%v CrossPerson=%v, want both true", c.turn.ProfileRequired, c.turn.CrossPerson)
	}
}

func TestProbeAnnouncesCrossPersonFeatureOnlyForAllowListedBinary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		version string
		want    bool
	}{
		{version: "0.161.0", want: true},
		// D-172 item 4: the newest versions of the range announce the capability too; a version outside it does not.
		{version: "0.200.0", want: true},
		{version: "1.0.0", want: false},
	}
	for _, tc := range cases {
		l := &link{}
		w := hostWith(t, l, &versionedCLI{l: l, version: tc.version}, map[string]bool{"codex": true})
		infos := w.Probe(context.Background())
		if len(infos) != 1 {
			t.Fatalf("probe %v, want one executor", infos)
		}
		var features []string
		if err := json.Unmarshal(infos[0].Capabilities, &features); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(features, orch.CrossPersonFeature); got != tc.want {
			t.Fatalf("version %s announces %v, want %v (features %v)", tc.version, got, tc.want, features)
		}
	}
}
