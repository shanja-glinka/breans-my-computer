//go:build live

// A live check against the network and the pinned browser:
//
//	go test -tags live -run Live -v ./adapters/webpage -browser.root=<scratch directory> -live.url=<public page>
package webpage

import (
	"context"
	"flag"
	"testing"
	"time"
)

var liveURL = flag.String("live.url", "https://example.com/", "the public page of the live check")

func TestLiveLook(t *testing.T) {
	if *browserRoot == "" {
		t.Skip("-browser.root is not set")
	}
	short, stop := context.WithTimeout(context.Background(), 3*time.Second)
	_, err := ready(short, *browserRoot, Client())
	stop()
	t.Log("the first call:", err)
	ctx, done := context.WithTimeout(context.Background(), 10*time.Minute)
	defer done()
	program, err := ready(ctx, *browserRoot, Client())
	if err != nil {
		t.Fatal(err)
	}
	r := Request{URL: *liveURL}
	u, err := checkRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := lookWith(ctx, program, u, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %q at %s, %d bytes, console %q\n%.1500s", time.Since(start).Round(time.Millisecond), got.Title, got.FinalURL, len(got.Text), got.Console, got.Text)
}
