package speechengine

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestWAVRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.wav")
	if err := WriteWAV(p, []int16{1, -2, 32767, -32768}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadWAV(p)
	if err != nil || !reflect.DeepEqual(got, []int16{1, -2, 32767, -32768}) {
		t.Fatal(got, err)
	}
}
