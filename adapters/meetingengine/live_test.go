//go:build live

// Live checks against the network, the pinned tools and public meeting services:
//
//	go test -tags live -run Live -v -timeout 30m ./adapters/meetingengine -live.dir=<scratch directory>
//
// No account is created or used; the bot is named "Notes bot".
package meetingengine

import (
	"context"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

var liveDir = flag.String("live.dir", "", "scratch directory of the live checks")

func liveTools(t *testing.T) (Toolset, videoengine.Toolset) {
	t.Helper()
	if *liveDir == "" {
		t.Skip("-live.dir is not set")
	}
	ctx, done := context.WithTimeout(context.Background(), 25*time.Minute)
	defer done()
	say := func(s string) { t.Log(s) }
	tools, err := Ensure(ctx, filepath.Join(*liveDir, "tools"), webpage.Client(), say)
	if err != nil {
		t.Fatal(err)
	}
	media, err := videoengine.Ensure(ctx, filepath.Join(*liveDir, "video"), &http.Client{Timeout: 20 * time.Minute}, say)
	if err != nil {
		t.Fatal(err)
	}
	return tools, media
}

func speak(t *testing.T, media videoengine.Toolset, voice, path string, lines ...string) {
	t.Helper()
	_ = os.Remove(path)
	var all []videoengine.Line
	for _, l := range lines {
		all = append(all, videoengine.Line{Text: l, Pause: 1.2})
	}
	if _, err := media.Speak(context.Background(), all, voice, t.TempDir(), path); err != nil {
		t.Fatal(err)
	}
}

func TestLiveSpeechToText(t *testing.T) {
	tools, media := liveTools(t)
	for _, c := range []struct {
		voice, lang string
		lines       []string
	}{
		{"ru", "auto", []string{"Добрый день, начинаем обсуждение плана работы.", "Отчёт нужно подготовить до пятницы."}},
		{"en", "auto", []string{"Good morning, let us discuss the release plan.", "The report is due on Friday."}},
	} {
		wav := filepath.Join(*liveDir, "speech-"+c.voice+".wav")
		speak(t, media, c.voice, wav, c.lines...)
		start := time.Now()
		segments, err := speechengine.TranscribeFile(context.Background(), tools.Toolset, media, wav, speechengine.TranscribeOptions{Language: c.lang})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s (%s):", c.voice, time.Since(start).Round(time.Millisecond))
		for _, s := range segments {
			t.Logf("  %.2f-%.2f %s", s.Start, s.End, s.Text)
		}
		if len(segments) == 0 {
			t.Error("nothing recognised")
		}
	}
}
