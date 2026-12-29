package attachmentmedia

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
)

const (
	audioSeconds = 30
	sampleRate   = 16000
	sampleBytes  = 2
)

func (r *Reader) audio(ctx context.Context, input mediaInput) string {
	pcm, err := input.decode(ctx, nil, []string{
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-ac", "1", "-ar", "16000", "-t", "30", "-f", "s16le", "pipe:1",
	}, audioSeconds*sampleRate*sampleBytes)
	if err != nil || len(pcm) < sampleBytes || len(pcm)%sampleBytes != 0 {
		return ""
	}
	seconds, peak := audioStats(pcm)
	text := fmt.Sprintf("Decoded %.2f seconds from the start of the first audio track, up to 30 seconds; peak %.1f dBFS after downmix to mono.", seconds, peak)
	if peak <= -55 {
		return text + " The sampled audio is too quiet for reliable speech recognition."
	}
	return text + " For speech, call transcribe_audio."
}

func audioStats(pcm []byte) (seconds, peakDB float64) {
	peak := 0
	for i := 0; i < len(pcm); i += sampleBytes {
		bits := binary.LittleEndian.Uint16(pcm[i:])
		sample := int(bits)
		if bits >= 1<<15 {
			sample = (1 << 16) - sample
		}
		peak = max(peak, sample)
	}
	peakDB = -96
	if peak > 0 {
		peakDB = 20 * math.Log10(float64(peak)/32768)
	}
	return float64(len(pcm)) / (sampleRate * sampleBytes), peakDB
}
