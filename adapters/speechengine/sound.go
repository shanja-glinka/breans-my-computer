package speechengine

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
)

// SampleRate is the rate of all sound of this package: 16 kHz mono s16le.
const SampleRate = 16000

// Quietest is the middle of the Quietest 100 ms of s at or after from, where a long utterance is cut between words.
func Quietest(s []int16, from int) int {
	const window = SampleRate / 10
	best, bestEnergy := len(s), int64(-1)
	for at := max(from, 0); at+window <= len(s); at += window / 2 {
		var e int64
		for _, v := range s[at : at+window] {
			e += int64(v) * int64(v)
		}
		if bestEnergy < 0 || e < bestEnergy {
			best, bestEnergy = at+window/2, e
		}
	}
	return best
}

// louder raises quiet speech: the recognisers lose words of a faint signal.
func louder(s []int16) []int16 {
	peak := 0
	for _, v := range s {
		peak = max(peak, int(v), -int(v))
	}
	if peak == 0 || peak >= 16000 {
		return s
	}
	gain := min(29000/float64(peak), 20)
	out := make([]int16, len(s))
	for i, v := range s {
		out[i] = int16(float64(v) * gain)
	}
	return out
}

// DecodePCM reads little-endian 16-bit samples.
func DecodePCM(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[2*i:])) //nolint:gosec // the bits of a signed sample
	}
	return out
}

// WAVHeader is the header WriteWAV puts before n samples.
func WAVHeader(n int) []byte {
	b := make([]byte, 44)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+2*n)) //nolint:gosec // bounded by the length of a piece of audio
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], SampleRate)
	binary.LittleEndian.PutUint32(b[28:], 2*SampleRate)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(2*n)) //nolint:gosec // bounded by the length of a piece of audio
	return b
}

// WriteWAV writes samples as a private 16 kHz mono WAV file.
func WriteWAV(p string, s []int16) error {
	b := append(WAVHeader(len(s)), make([]byte, 2*len(s))...)
	for i, v := range s {
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(v)) //nolint:gosec // the bits of a signed sample
	}
	return os.WriteFile(p, b, 0o600)
}

// wavData opens a WAV file of the form WriteWAV and ffmpeg write (16 kHz mono s16le) at its samples.
func wavData(p string) (*os.File, int64, error) {
	f, err := os.Open(p) //nolint:gosec // p is a file of the private scratch or meeting directory
	if err != nil {
		return nil, 0, err
	}
	fail := func(err error) (*os.File, int64, error) {
		_ = f.Close()
		return nil, 0, fmt.Errorf("speechengine: not a WAV file of the engine: %w", err)
	}
	var head [12]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return fail(err)
	}
	for {
		var chunk [8]byte
		if _, err := io.ReadFull(f, chunk[:]); err != nil {
			return fail(err)
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		if string(chunk[:4]) == "data" {
			return f, size / 2, nil
		}
		if _, err := f.Seek(size+size%2, io.SeekCurrent); err != nil {
			return fail(err)
		}
	}
}

// ReadWAV reads a whole WAV file of the form WriteWAV writes.
func ReadWAV(p string) ([]int16, error) {
	f, n, err := wavData(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 2*n))
	if err != nil {
		return nil, err
	}
	return DecodePCM(b), nil
}
