//go:build live

// The live check downloads the pinned tools (about 700 MB) into the directory and recognises a recording:
//
//	go test -tags live -run Live -v -timeout 30m ./adapters/speechengine -live.dir=<directory> -live.wav=<16-bit mono WAV> -live.lang=ru
package speechengine

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

var (
	liveDir  = flag.String("live.dir", "", "scratch directory of the live check")
	liveWAV  = flag.String("live.wav", "", "recording to recognise")
	liveLang = flag.String("live.lang", "", "language of the recording")
)

func TestLiveDictation(t *testing.T) {
	if *liveDir == "" || *liveWAV == "" {
		t.Skip("-live.dir and -live.wav are not set")
	}
	ctx, done := context.WithTimeout(context.Background(), 25*time.Minute)
	defer done()
	tools, err := Ensure(ctx, filepath.Join(*liveDir, "tools"), webpage.Client(), func(s string) { t.Log(s) })
	if err != nil {
		t.Fatal(err)
	}
	if err := tools.Check(ctx); err != nil {
		t.Fatal(err)
	}
	recording, err := os.ReadFile(*liveWAV)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	start := time.Now()
	text, err := TranscribeDictation(ctx, tools, recording, *liveLang, work)
	if err != nil || text == "" {
		t.Fatalf("%q, %v", text, err)
	}
	t.Logf("%s: %s", time.Since(start).Round(time.Millisecond), text)
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Fatalf("the sound stayed on the disk: %v, %v", left, err)
	}
}
