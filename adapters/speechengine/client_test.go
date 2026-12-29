package speechengine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/breans-speech/client"
)

type fakeClient struct {
	requests  []client.Request
	audio     [][]byte
	confirmed []string
	result    client.Job
	err       error
}

func (c *fakeClient) Transcribe(_ context.Context, audio io.Reader, r client.Request, progress func(client.Job)) (client.Job, error) {
	data, err := io.ReadAll(audio)
	if err != nil {
		return client.Job{}, err
	}
	c.audio = append(c.audio, data)
	c.requests = append(c.requests, r)
	if progress != nil {
		progress(client.Job{ProcessedSeconds: 2.5})
	}
	return c.result, c.err
}

func (c *fakeClient) Confirm(_ context.Context, id string) error {
	c.confirmed = append(c.confirmed, id)
	return nil
}

func TestDictation(t *testing.T) {
	for locale, want := range map[string][]string{
		"de-DE": {"de", "en", "ru"}, "ru": {"ru", "en"}, "EN_us": {"en", "ru"}, "": {"en", "ru"}, "auto": {"en", "ru"},
	} {
		c := &fakeClient{result: client.Job{ID: "dictation", Transcript: &client.Transcript{Text: "heard", Speech: true}}}
		r := Recognizer{Client: c}
		text, err := r.Dictation(t.Context(), []byte("original"), locale)
		if err != nil || text != "heard" || string(c.audio[0]) != "original" || !reflect.DeepEqual(c.requests, []client.Request{{Use: "dictation", Languages: want}}) || !slices.Equal(c.confirmed, []string{"dictation"}) {
			t.Fatalf("%s: %v %v %v", locale, c.requests, c.confirmed, err)
		}
	}
}

func TestRecordingsStaySeparate(t *testing.T) {
	segment := Line{Start: 0.1, End: 0.3, Text: "voice"}
	c := &fakeClient{result: client.Job{ID: "part", Transcript: &client.Transcript{Speech: true, Segments: []Line{segment}}}}
	r := Recognizer{Client: c}
	sounds := [][]int16{{1, 2}, {-1, 5, 8}}
	lines, err := r.Batch(t.Context(), sounds)
	if err != nil || !reflect.DeepEqual(lines, [][]Line{{segment}, {segment}}) || !reflect.DeepEqual(c.audio, [][]byte{wav(sounds[0]), wav(sounds[1])}) {
		t.Fatalf("%v %v", lines, err)
	}
	p := filepath.Join(t.TempDir(), "recording")
	if err := os.WriteFile(p, []byte("compressed"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.result.Transcript = &client.Transcript{Text: "all", ProcessedSeconds: 3.4, Speech: true}
	got, err := r.TranscribeFile(t.Context(), p)
	if err != nil || !slices.Equal(got, []Line{{End: 3.4, Text: "all"}}) || string(c.audio[2]) != "compressed" || len(c.confirmed) != 3 {
		t.Fatalf("%v %v", got, err)
	}
	for _, request := range c.requests {
		if !reflect.DeepEqual(request, client.Request{Use: "recording"}) {
			t.Fatalf("%+v", request)
		}
	}
	c.result.Transcript.Truncated = true
	if got, err := r.TranscribeFile(t.Context(), p); len(got) != 1 || err == nil || !strings.Contains(err.Error(), "3.4") {
		t.Fatalf("truncation: %v %v", got, err)
	}
	if err := os.Symlink(p, p+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TranscribeFile(t.Context(), p+".link"); err == nil || len(c.requests) != 4 {
		t.Fatal("followed a recording link")
	}
}

func TestFailuresAndCleanup(t *testing.T) {
	home := t.TempDir()
	old := filepath.Join(home, "tools", "meetings", "2026.12.1")
	sibling := filepath.Join(filepath.Dir(old), "2026.12.2")
	for _, dir := range []string{old, sibling} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	failure := &client.Error{Code: "memory_limit", Message: "private", Action: "private"}
	c := &fakeClient{err: failure, result: client.Job{ID: "failed", Error: failure}}
	r := Recognizer{Client: c, ProgramHome: home}
	if _, err := r.Dictation(t.Context(), nil, ""); !errors.Is(err, Failure("memory_limit")) || !strings.Contains(err.Error(), "памяти") || strings.Contains(err.Error(), "private") || !slices.Equal(c.confirmed, []string{"failed"}) {
		t.Fatalf("%v %v", err, c.confirmed)
	}
	c.err = nil
	c.result = client.Job{ID: "silence", Transcript: &client.Transcript{}}
	if text, err := r.Dictation(t.Context(), nil, ""); err != nil || text != "" {
		t.Fatal(text, err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("early cleanup")
	}
	c.result.Transcript = &client.Transcript{Speech: true, Text: "ok"}
	if _, err := r.Batch(t.Context(), [][]int16{{1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("legacy set retained")
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatal("removed unrelated set")
	}
}

func TestCleanupRefusesLinks(t *testing.T) {
	home := t.TempDir()
	other := filepath.Join(home, "other")
	if err := os.MkdirAll(filepath.Join(other, "2026.12.1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "tools"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(home, "tools", "meetings")); err != nil {
		t.Fatal(err)
	}
	removeLegacy(home)
	if _, err := os.Stat(filepath.Join(other, "2026.12.1")); err != nil {
		t.Fatal(err)
	}
}

func TestVoiceUsesServerLimitAndLiveProgress(t *testing.T) {
	c := &fakeClient{result: client.Job{ID: "v", Transcript: &client.Transcript{Text: "heard", ProcessedSeconds: 3}}}
	var seen float64
	tr, err := (Recognizer{Client: c}).Voice(t.Context(), []byte("sound"), "ru", 3, func(p float64) { seen = p })
	if err != nil || seen != 2.5 || tr.ProcessedSeconds != 3 || c.requests[0].Use != "voice_message" || c.requests[0].MaxSeconds != 3 || !slices.Equal(c.confirmed, []string{"v"}) {
		t.Fatalf("voice: %v %v %v", seen, c.requests, err)
	}
}
