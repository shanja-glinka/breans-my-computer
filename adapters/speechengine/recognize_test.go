package speechengine

import (
	"encoding/binary"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRecognitionText(t *testing.T) {
	lines := parseLines("0.102 -- 8.556: Первая фраза.\n9.254 -- 11.264: second\n12.0 -- 12.5: \nnot a line\n")
	if len(lines) != 2 || lines[0].Text != "Первая фраза." || lines[1].Start != 9.254 {
		t.Fatalf("%+v", lines)
	}
	got := split(lines, []float64{0, 9}, []float64{8.9, 14})
	if len(got) != 2 || len(got[0]) != 1 || got[0][0].Text != "Первая фраза." || got[1][0].Text != "second" || got[1][0].Start > 0.26 {
		t.Fatalf("%+v", got)
	}
	var l Language
	l.Set("auto")
	ru := []Line{{Text: "Мы обсуждаем план работы на следующую неделю и сроки выпуска новой версии"}}
	en := []Line{{Text: "We are discussing the plan for the next week and the date of the new release"}}
	if got := l.choose(ru, ru); got[0].Text != ru[0].Text || l.locked != modelRussian {
		t.Fatalf("russian speech: %q", l.locked)
	}
	// The meeting turns to English: the choice reopens after three runs.
	for range 3 {
		l.check(en)
	}
	if l.locked != "" {
		t.Fatal("the choice did not reopen")
	}
	if got := l.choose(en, en); got[0].Text != en[0].Text || l.locked != modelMulti {
		t.Fatalf("english speech: %q", l.locked)
	}
	l.Set("ru-RU")
	if l.fixed != modelRussian {
		t.Fatal("a requested language")
	}
	l.Set("de")
	if l.fixed != modelMulti {
		t.Fatal("another language")
	}
}

func TestOneEmptyModelDoesNotLoseTheOther(t *testing.T) {
	latin := []Line{{Text: "release on Friday"}}
	var l Language
	if got := l.choose(latin, nil); len(got) != 1 {
		t.Fatalf("only the russian model heard: %+v", got)
	}
	if got := l.choose(nil, latin); len(got) != 1 {
		t.Fatalf("only the other model heard: %+v", got)
	}
}

func TestWAVRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.wav")
	if err := WriteWAV(p, []int16{1, -2, 32767, -32768}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadWAV(p)
	if err != nil || !reflect.DeepEqual(got, []int16{1, -2, 32767, -32768}) {
		t.Fatal(got, err)
	}
	if q := louder([]int16{100, -200}); q[1] != -4000 {
		t.Fatalf("gain %v", q)
	}
}

// A recording comes from a person's device: only speech this package can read is taken, whatever its header claims.
func TestDictatedRecording(t *testing.T) {
	wav := func(rate, channels, bits, samples int) []byte {
		b := append(WAVHeader(samples), make([]byte, 2*samples)...)
		binary.LittleEndian.PutUint16(b[22:], uint16(channels))
		binary.LittleEndian.PutUint32(b[24:], uint32(rate))
		binary.LittleEndian.PutUint16(b[34:], uint16(bits))
		return b
	}
	for rate, want := range map[int]int{16000: 4800, 48000: 1600, 8000: 9600} {
		got, err := dictated(wav(rate, 1, 16, 4800))
		if err != nil || len(got) != want {
			t.Errorf("%d Hz: %d samples, %v", rate, len(got), err)
		}
	}
	// An app may put chunks of its own before the sound.
	b := wav(16000, 1, 16, 10)
	padded := append(append(append([]byte(nil), b[:36]...), 'F', 'L', 'L', 'R', 3, 0, 0, 0, 1, 2, 3, 0), b[36:]...)
	if got, err := dictated(padded); err != nil || len(got) != 10 {
		t.Errorf("a chunk before the sound: %d, %v", len(got), err)
	}
	broken := wav(16000, 1, 16, 10)
	binary.LittleEndian.PutUint32(broken[16:], 1<<31)
	for name, b := range map[string][]byte{
		"empty": nil, "not wav": []byte("ID3 something else entirely"), "stereo": wav(16000, 2, 16, 10), "8 bits": wav(16000, 1, 8, 10),
		"rate": wav(96000, 1, 16, 10), "too long": wav(8000, 1, 16, 8000*(MaxDictationSeconds+6)), "a chunk past the end": broken, "header only": wav(16000, 1, 16, 0)[:30],
	} {
		if _, err := dictated(b); !errors.Is(err, ErrRecording) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
