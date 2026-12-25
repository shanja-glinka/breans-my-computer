package workapi

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// brokenCatalog cannot read the store.
type brokenCatalog struct{}

func (brokenCatalog) Works(context.Context) ([]string, error) {
	return nil, errors.New("database is locked")
}

// TestPingAnswersWithoutWorkIDsAndRefusesWhenTheStoreCannotBeRead: the ping reads the catalog once, sends none of its ids,
// takes no arguments, and a store that cannot be read is a refusal the client reports.
func TestPingAnswersWithoutWorkIDsAndRefusesWhenTheStoreCannotBeRead(t *testing.T) {
	catalog := &fakeCatalog{ids: []string{"w1", "w2"}}
	client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: catalog}), 5*time.Second)
	ctx := context.Background()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	if catalog.count() != 1 {
		t.Fatalf("the catalog was read %d times", catalog.count())
	}
	resp, err := client.Do(ctx, workv1.Request{Op: OpPing})
	if err != nil || resp.Error != nil || resp.Works != nil || resp.Receipt != nil {
		t.Fatalf("the answer carries more than the ping: %+v, %v", resp, err)
	}
	if resp, err = client.Do(ctx, workv1.Request{Op: OpPing, WorkID: "w1"}); err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("ping with an argument: %+v, %v", resp, err)
	}
	broken := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: brokenCatalog{}}), 5*time.Second)
	var remote *RemoteError
	if err := broken.Ping(ctx); !errors.As(err, &remote) {
		t.Fatalf("a store that cannot be read: %v", err)
	}
}

// TestPingGivesUpOnAConnectionThatIsAcceptedAndNeverAnswered: a peer that accepts and stays silent makes Ping fail within the
// client's timeout, and a socket nobody listens on fails at once.
func TestPingGivesUpOnAConnectionThatIsAcceptedAndNeverAnswered(t *testing.T) {
	dir := shortDir(t)
	path := filepath.Join(dir, "silent.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	defer func() { _ = l.Close() }()
	release := make(chan struct{})
	defer close(release)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { <-release; _ = c.Close() }()
		}
	}()
	start := time.Now()
	if err := NewClient(path, 200*time.Millisecond).Ping(context.Background()); err == nil {
		t.Fatal("a silent peer answered the ping")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the ping waited %s", took)
	}
	if err := NewClient(filepath.Join(dir, "none.sock"), time.Second).Ping(context.Background()); err == nil {
		t.Fatal("a missing socket answered the ping")
	}
}

// TestPingEndsWhenItsContextIsCanceled: a ping that waits for a silent peer returns when its context is canceled, not when
// the client's timeout passes.
func TestPingEndsWhenItsContextIsCanceled(t *testing.T) {
	path := filepath.Join(shortDir(t), "silent.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	defer func() { _ = l.Close() }()
	release := make(chan struct{})
	defer close(release)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { <-release; _ = c.Close() }()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() { errs <- NewClient(path, time.Minute).Ping(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("a canceled ping succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the ping did not end with its context")
	}
}
