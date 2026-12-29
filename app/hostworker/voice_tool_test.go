package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

type testVoiceCore struct{ speechStand }

func (s *testVoiceCore) SpeechRecording(context.Context, speechv1.Lease) ([]byte, error) {
	return make([]byte, 44+10*32000), nil
}

func TestVoicePollRenewsDuringStartupAndReportsActualCoverage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lease := &speechv1.Lease{Kind: "voice", ID: "m", LeaseID: "l"}
		core := &testVoiceCore{speechStand{ready: true, jobs: []speechv1.PollResponse{{Recording: lease, MaxSeconds: 8, Language: "ru", Voice: true}}}}
		core.voice = func(_ context.Context, _ []byte, lang string, seconds float64, progress func(float64)) (VoiceText, error) {
			if seconds != 8 || lang != "ru" {
				t.Error("wrong recognition request")
			}
			time.Sleep(4 * time.Second)
			progress(2)
			time.Sleep(2 * time.Second)
			return VoiceText{Text: "words", Language: "ru", Model: "test", ProcessedMs: 8000}, nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		NewSpeech(core, core, true, slog.Default()).Run(ctx)
		if len(core.answers) != 1 || core.answers[0].ProcessedMs != 8000 || core.answers[0].Model != "test" || core.answers[0].Language != "ru" || core.answers[0].Lease != *lease || len(core.renewals) < 4 {
			t.Fatalf("answers %v renewals %d", core.answers, len(core.renewals))
		}
		for i, b := range core.renewals {
			if !b.Voice || *b.Working != *lease || i < 3 && b.Progress != 0 || i >= 3 && b.Progress != 0.25 {
				t.Errorf("renewal %d: %+v", i, b)
			}
		}
	})
}

func TestVoiceGrantedAcrossCalls(t *testing.T) {
	for _, kind := range []string{"voice", "listen"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				core := &speechStand{ready: true}
				jobs, checks, starts := 0, 0, 0
				core.voice = func(context.Context, []byte, string, float64, func(float64)) (VoiceText, error) {
					jobs++
					time.Sleep(31 * time.Second)
					return VoiceText{Text: "local", Language: "ru", Model: "test", ProcessedMs: 2300}, nil
				}
				s := NewSpeech(core, core, false, slog.Default())
				var v voiceJobs
				read := func(_ context.Context, check bool) (toolv1.Result, error) {
					if check {
						checks++
						return toolv1.Result{}, nil
					}
					starts++
					if starts == 1 {
						return toolv1.Result{Voice: &toolv1.VoiceRead{State: "working"}}, nil
					}
					if len(core.answers) > 0 {
						return toolv1.Result{Voice: &toolv1.VoiceRead{State: "ready"}, Data: []byte("committed")}, nil
					}
					return toolv1.Result{Voice: &toolv1.VoiceRead{State: "granted", LimitMs: 180000, Grant: &speechv1.Lease{Kind: kind, ID: "m", LeaseID: "l"}}}, nil
				}
				call := func() toolv1.Result {
					r, err := v.transcribe(t.Context(), t.Context(), s, voiceSource{media: "m"}, read)
					if err != nil {
						t.Fatal(err)
					}
					return r
				}
				start := time.Now()
				if r := call(); r.Voice.State != "working" || time.Since(start) != 25*time.Second || r.Reason == "" {
					t.Fatalf("wait: %+v", r)
				}
				r := call()
				if jobs != 1 || checks != 1 || r.Voice.State != "ready" || r.Voice.Grant != nil {
					t.Fatalf("jobs=%d checks=%d result=%+v", jobs, checks, r)
				}
				if kind == "listen" {
					if string(r.Data) != "local" || len(core.answers) != 0 || len(core.renewals) != 0 {
						t.Fatal("listen disclosed its text or renewed")
					}
				} else if string(r.Data) != "committed" || len(core.answers) != 1 || len(core.renewals) < 20 {
					t.Fatal("shared text bypassed Core or lost lease")
				}
			})
		})
	}
}

func TestVoiceReleasesOnCancellationOrDeniedRecheck(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			turn, cancel := context.WithCancel(t.Context())
			defer cancel()
			core := &speechStand{ready: true, voice: func(context.Context, []byte, string, float64, func(float64)) (VoiceText, error) {
				if cancelled {
					cancel()
				}
				return VoiceText{Text: "private"}, nil
			}}
			s := NewSpeech(core, core, false, slog.Default())
			_, err := new(voiceJobs).transcribe(t.Context(), turn, s, voiceSource{media: "m"}, func(_ context.Context, check bool) (toolv1.Result, error) {
				if check {
					return toolv1.Result{}, errors.New("source removed")
				}
				return toolv1.Result{Voice: &toolv1.VoiceRead{State: "granted", LimitMs: 180000, Grant: &speechv1.Lease{Kind: "voice", ID: "m", LeaseID: "l"}}}, nil
			})
			if err == nil || len(core.answers) != 1 || core.answers[0].Failure != speechv1.FailureReleased || core.answers[0].Text != "" {
				t.Fatal("cancelled recognition published text or left a lease")
			}
		})
	}
}

func TestProductTranscriptionIsNeverReplayed(t *testing.T) {
	calls := 0
	reads := toolReads{
		turn: t.Context(), remaining: 100000, cache: map[string]cachedToolResult{}, trace: func(context.Context, toolTrace) error { return nil },
		invoke: func(context.Context, producttools.Call) (producttools.Result, error) {
			calls++
			if calls == 1 {
				return producttools.Result{Voice: &toolv1.VoiceRead{State: "none", Reason: "not_addressed"}}, nil
			}
			return producttools.Result{Voice: &toolv1.VoiceRead{State: "ready"}, Data: []byte("now ready")}, nil
		},
	}
	for i := range 2 {
		out, err := reads.read(t.Context(), producttools.Call{CallID: "c", Operation: producttools.OpTranscribeAudio, MessageID: "msg", MediaID: "file", Revision: 1})
		if err != nil || i == 0 && out.Reason == "" || i == 1 && string(out.Data) != "now ready" || len(reads.cache) != 0 {
			t.Fatalf("read: %+v %v", out, err)
		}
	}
}

func TestVoiceGrantArrivingAfterTurnEndIsReleased(t *testing.T) {
	core := &speechStand{ready: true}
	var jobs voiceJobs
	_, err := jobs.transcribe(t.Context(), t.Context(), NewSpeech(core, core, false, slog.Default()), voiceSource{media: "m"}, func(context.Context, bool) (toolv1.Result, error) {
		jobs.stop()
		return toolv1.Result{Voice: &toolv1.VoiceRead{State: "granted", LimitMs: 180000, Grant: &speechv1.Lease{Kind: "voice", ID: "m", LeaseID: "l"}}}, nil
	})
	if !errors.Is(err, context.Canceled) || len(core.answers) != 1 || core.answers[0].Failure != speechv1.FailureReleased {
		t.Fatal("late grant escaped the turn")
	}
}

func TestOriginalVoicePrefixIsAFile(t *testing.T) {
	reads := toolReads{
		workdir: t.TempDir(), nativeAllowed: true, remaining: 100000, cache: map[string]cachedToolResult{},
		trace: func(context.Context, toolTrace) error { return nil },
		invoke: func(context.Context, producttools.Call) (producttools.Result, error) {
			return producttools.Result{Status: "partial", Voice: &toolv1.VoiceRead{DurationMs: 300000}, Data: []byte("bounded waveform")}, nil
		},
	}
	out, err := reads.read(t.Context(), producttools.Call{CallID: "c", Operation: "read_attachment", MessageID: "m", MediaID: "00000000-0000-4000-8000-00000000000a", Revision: 1, Representation: "original"})
	if err != nil || len(out.Data) != 0 || out.Status != "partial" {
		t.Fatalf("read: %+v %v", out, err)
	}
	if data, err := os.ReadFile(out.LocalPath); err != nil || string(data) != "bounded waveform" {
		t.Fatalf("original prefix: %q %v", data, err)
	}
}
