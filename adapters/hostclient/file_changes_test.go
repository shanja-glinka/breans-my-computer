package hostclient

import (
	"context"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type fileChangeTransportFunc func(context.Context, string, string, any, any) error

func (f fileChangeTransportFunc) Post(ctx context.Context, path, route string, in, out any) error {
	return f(ctx, path, route, in, out)
}

func TestFileChangesSyncUsesTheHostRouteAndRefusesMalformedBatches(t *testing.T) {
	posted := 0
	c := &Client{hostID: "test-host", http: fileChangeTransportFunc(func(_ context.Context, path, route string, in, out any) error {
		posted++
		if path != orchv1.FileChangesHostPath("test-host") || route != hostv1.RouteClass {
			t.Fatalf("file changes posted to %q with route class %q", path, route)
		}
		if req, ok := in.(orchv1.FileChangeSync); !ok || !slices.Equal(req.Held, []string{"set"}) {
			t.Fatal("sync did not send the held set")
		}
		*out.(*orchv1.FileChangeAnswer) = orchv1.FileChangeAnswer{
			Header: wire.V1(), Orders: []orchv1.FileChangeOrder{{ID: "set", OrderID: "order", Do: orchv1.FileChangeApply}},
		}
		return nil
	})}
	in := orchv1.FileChangeSync{Header: wire.V1(), Held: []string{""}}
	if _, err := c.SyncFileChanges(t.Context(), in); err == nil || posted != 0 {
		t.Fatal("client sent a malformed sync batch")
	}
	in.Held = []string{"set"}
	out, err := c.SyncFileChanges(t.Context(), in)
	if err != nil || posted != 1 || len(out.Orders) != 1 || out.Orders[0].OrderID != "order" {
		t.Fatalf("sync did not return the issued order: %v", err)
	}
}
