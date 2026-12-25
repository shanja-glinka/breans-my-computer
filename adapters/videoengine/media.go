package videoengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Media runs ffmpeg and ffprobe of a toolset on files the caller opened. Inputs are passed as open descriptors (never as
// paths), so the programs read exactly the files the caller checked; outputs go to a private directory the caller owns.
type Media struct {
	FFmpeg  string
	FFprobe string
}

// run starts program with args; inputs[i] is the descriptor 3+i of the program.
func run(ctx context.Context, program string, args []string, inputs []*os.File) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // program is an executable of the toolset checked by its sha256 before the run
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.ExtraFiles = inputs
	cmd.Env = []string{}
	for _, f := range inputs {
		if _, err := f.Seek(0, 0); err != nil {
			return nil, nil, err
		}
	}
	err = cmd.Run()
	if err != nil {
		return out.Bytes(), errb.Bytes(), fmt.Errorf("%s: %w: %s", filepath.Base(program), err, tailText(errb.String()))
	}
	return out.Bytes(), errb.Bytes(), nil
}

// in returns the ffmpeg arguments that open input i (descriptor 3+i).
func in(i int, before ...string) []string {
	return append(append([]string{}, before...), "-fd", strconv.Itoa(3+i), "-i", "fd:")
}

// base are the first arguments of every run of ffmpeg: quiet, never reading the terminal.
func base() []string { return []string{"-hide_banner", "-nostdin", "-loglevel", "error"} }

// Info describes a media file.
type Info struct {
	Duration   float64
	Format     string
	Size       int64
	Bitrate    int64
	Width      int
	Height     int
	FPS        float64
	VideoCodec string
	PixFmt     string
	AudioCodec string
	SampleRate int
	Channels   int
	HasVideo   bool
	HasAudio   bool
}

// Probe describes the file.
func (m Media) Probe(ctx context.Context, f *os.File) (Info, error) {
	out, _, err := run(ctx, m.FFprobe, []string{"-v", "error", "-fd", "3", "-print_format", "json", "-show_format", "-show_streams", "fd:"}, []*os.File{f})
	if err != nil {
		return Info{}, err
	}
	var raw struct {
		Format struct {
			Name     string `json:"format_name"`
			Duration string `json:"duration"`
			Size     string `json:"size"`
			Bitrate  string `json:"bit_rate"`
		} `json:"format"`
		Streams []struct {
			Type       string `json:"codec_type"`
			Codec      string `json:"codec_name"`
			Width      int    `json:"width"`
			Height     int    `json:"height"`
			PixFmt     string `json:"pix_fmt"`
			Rate       string `json:"avg_frame_rate"`
			SampleRate string `json:"sample_rate"`
			Channels   int    `json:"channels"`
			Duration   string `json:"duration"`
			Disp       struct {
				Attached int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return Info{}, fmt.Errorf("ffprobe: %w", err)
	}
	info := Info{Format: raw.Format.Name}
	info.Duration, _ = strconv.ParseFloat(raw.Format.Duration, 64)
	info.Size, _ = strconv.ParseInt(raw.Format.Size, 10, 64)
	info.Bitrate, _ = strconv.ParseInt(raw.Format.Bitrate, 10, 64)
	for _, s := range raw.Streams {
		switch {
		case s.Type == "video" && !info.HasVideo && s.Disp.Attached == 0:
			info.HasVideo, info.VideoCodec, info.Width, info.Height, info.PixFmt = true, s.Codec, s.Width, s.Height, s.PixFmt
			info.FPS = ratio(s.Rate)
		case s.Type == "audio" && !info.HasAudio:
			info.HasAudio, info.AudioCodec, info.Channels = true, s.Codec, s.Channels
			info.SampleRate, _ = strconv.Atoi(s.SampleRate)
		}
		if info.Duration == 0 {
			info.Duration, _ = strconv.ParseFloat(s.Duration, 64)
		}
	}
	if !info.HasVideo && !info.HasAudio {
		return info, errors.New("the file has neither picture nor sound")
	}
	return info, nil
}

func ratio(s string) float64 {
	a, b, ok := strings.Cut(s, "/")
	if !ok {
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
	x, _ := strconv.ParseFloat(a, 64)
	y, _ := strconv.ParseFloat(b, 64)
	if y == 0 {
		return 0
	}
	return x / y
}

// Loudness is the EBU R128 measurement of the sound of a file.
type Loudness struct {
	Integrated float64 // LUFS
	Range      float64 // LU
	TruePeak   float64 // dBTP
}

var (
	reI    = regexp.MustCompile(`(?m)^\s*I:\s*(-?[0-9.]+|-inf) LUFS`)
	reLRA  = regexp.MustCompile(`(?m)^\s*LRA:\s*(-?[0-9.]+) LU`)
	rePeak = regexp.MustCompile(`(?m)^\s*Peak:\s*(-?[0-9.]+|-inf) dBFS`)
)

// Measure reads the loudness of the sound of f.
func (m Media) Measure(ctx context.Context, f *os.File) (Loudness, error) {
	args := append(append([]string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "info"}, in(0)...),
		"-map", "0:a:0", "-af", "ebur128=peak=true", "-f", "null", "-")
	_, errb, err := run(ctx, m.FFmpeg, args, []*os.File{f})
	if err != nil {
		return Loudness{}, err
	}
	s := string(errb)
	if i := strings.LastIndex(s, "Summary:"); i >= 0 {
		s = s[i:]
	}
	num := func(re *regexp.Regexp) float64 {
		mm := re.FindStringSubmatch(s)
		if len(mm) < 2 || mm[1] == "-inf" {
			return math.Inf(-1)
		}
		v, _ := strconv.ParseFloat(mm[1], 64)
		return v
	}
	return Loudness{Integrated: num(reI), Range: num(reLRA), TruePeak: num(rePeak)}, nil
}

// Spans finds long black pictures and long silences.
func (m Media) Spans(ctx context.Context, f *os.File, info Info) (black, silent [][2]float64, err error) {
	args := append([]string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "info"}, in(0)...)
	if info.HasVideo {
		args = append(args, "-map", "0:v:0", "-vf", "blackdetect=d=0.4:pix_th=0.08")
	}
	if info.HasAudio {
		args = append(args, "-map", "0:a:0", "-af", "silencedetect=noise=-50dB:d=1.5")
	}
	args = append(args, "-f", "null", "-")
	_, errb, err := run(ctx, m.FFmpeg, args, []*os.File{f})
	if err != nil {
		return nil, nil, err
	}
	reB := regexp.MustCompile(`black_start:([0-9.]+) black_end:([0-9.]+)`)
	for _, mm := range reB.FindAllStringSubmatch(string(errb), -1) {
		a, _ := strconv.ParseFloat(mm[1], 64)
		b, _ := strconv.ParseFloat(mm[2], 64)
		black = append(black, [2]float64{a, b})
	}
	reS := regexp.MustCompile(`silence_start: (-?[0-9.]+)`)
	reE := regexp.MustCompile(`silence_end: ([0-9.]+)`)
	starts := reS.FindAllStringSubmatch(string(errb), -1)
	ends := reE.FindAllStringSubmatch(string(errb), -1)
	for i, mm := range starts {
		a, _ := strconv.ParseFloat(mm[1], 64)
		b := info.Duration
		if i < len(ends) {
			b, _ = strconv.ParseFloat(ends[i][1], 64)
		}
		silent = append(silent, [2]float64{max(0, a), b})
	}
	return black, silent, nil
}

// Frames extracts the pictures at the given seconds.
func (m Media) Frames(ctx context.Context, f *os.File, at []float64) ([]image.Image, error) {
	var out []image.Image
	for _, t := range at {
		args := append(append(base(), in(0, "-ss", sec(t))...),
			"-frames:v", "1", "-f", "image2pipe", "-c:v", "png", "-")
		b, _, err := run(ctx, m.FFmpeg, args, []*os.File{f})
		if err != nil {
			return nil, err
		}
		if len(b) == 0 {
			return nil, fmt.Errorf("no picture at %s s", sec(t))
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		out = append(out, img)
	}
	return out, nil
}

func sec(t float64) string { return strconv.FormatFloat(t, 'f', 3, 64) }

// videoOut are the encoder settings of every video the engine writes: H.264 High, yuv420p, AAC, fast start.
func videoOut(crf string) []string {
	return []string{
		"-c:v", "libx264", "-preset", "medium", "-crf", crf, "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "192k",
		"-ar", "48000", "-movflags", "+faststart",
	}
}

// Cut writes the part from..to of f (seconds; to zero is the end) to out, re-encoded at the exact frames.
func (m Media) Cut(ctx context.Context, f *os.File, from, to float64, out string) error {
	pre := []string{"-ss", sec(from)}
	if to > 0 {
		pre = append(pre, "-to", sec(to))
	}
	args := append(append(base(), in(0, pre...)...), videoOut("18")...)
	_, _, err := run(ctx, m.FFmpeg, append(args, "-y", out), []*os.File{f})
	return err
}

// Join puts files one after another into out: every part is brought to the size and rate of the first, a part without sound
// gets silence, and a crossfade of fade seconds (0 for a cut) joins the parts.
func (m Media) Join(ctx context.Context, files []*os.File, infos []Info, fade float64, out string) error {
	if len(files) < 2 {
		return errors.New("join needs at least two files")
	}
	w, h, fps := infos[0].Width, infos[0].Height, infos[0].FPS
	if w == 0 || h == 0 {
		return errors.New("the first file has no picture")
	}
	if fps <= 0 || fps > 120 {
		fps = 30
	}
	var args []string
	args = append(args, base()...)
	for i := range files {
		args = append(args, in(i)...)
	}
	var fc []string
	for i, inf := range infos {
		fc = append(fc, fmt.Sprintf("[%d:v:0]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=%s,format=yuv420p,settb=AVTB[v%d]",
			i, w, h, w, h, strconv.FormatFloat(fps, 'f', -1, 64), i))
		if inf.HasAudio {
			fc = append(fc, fmt.Sprintf("[%d:a:0]aresample=48000,aformat=channel_layouts=stereo,apad,atrim=0:%s[a%d]", i, sec(inf.Duration), i))
		} else {
			fc = append(fc, fmt.Sprintf("anullsrc=r=48000:cl=stereo,atrim=0:%s[a%d]", sec(inf.Duration), i))
		}
	}
	if fade <= 0 {
		var ins strings.Builder
		for i := range infos {
			fmt.Fprintf(&ins, "[v%d][a%d]", i, i)
		}
		fc = append(fc, fmt.Sprintf("%sconcat=n=%d:v=1:a=1[v][a]", ins.String(), len(infos)))
	} else {
		offset := 0.0
		pv, pa := "v0", "a0"
		for i := 1; i < len(infos); i++ {
			offset += infos[i-1].Duration - fade
			if infos[i-1].Duration <= fade || infos[i].Duration <= fade {
				return fmt.Errorf("a crossfade of %v s is longer than part %d", fade, i)
			}
			nv, na := fmt.Sprintf("x%d", i), fmt.Sprintf("y%d", i)
			fc = append(fc, fmt.Sprintf("[%s][v%d]xfade=transition=fade:duration=%s:offset=%s[%s]", pv, i, sec(fade), sec(offset), nv))
			fc = append(fc, fmt.Sprintf("[%s][a%d]acrossfade=d=%s[%s]", pa, i, sec(fade), na))
			pv, pa = nv, na
		}
		fc = append(fc, fmt.Sprintf("[%s]null[v]", pv), fmt.Sprintf("[%s]anull[a]", pa))
	}
	args = append(args, "-filter_complex", strings.Join(fc, ";"), "-map", "[v]", "-map", "[a]")
	args = append(append(args, videoOut("18")...), "-y", out)
	_, _, err := run(ctx, m.FFmpeg, args, files)
	return err
}

// Format is a frame shape a platform asks for.
type Format struct {
	Name          string
	Width, Height int
}

// Formats returns the shapes Fit knows, by name.
func Formats() map[string]Format {
	return map[string]Format{
		"16:9": {"16:9", 1920, 1080}, "9:16": {"9:16", 1080, 1920}, "1:1": {"1:1", 1080, 1080}, "4:5": {"4:5", 1080, 1350},
		"720p": {"16:9", 1280, 720},
	}
}

// Fit brings f to a format: "pad" puts the whole picture over a blurred copy of itself, "crop" fills the frame and cuts the
// edges (keep the subject in the middle), "bars" adds plain bars of colour bg.
func (m Media) Fit(ctx context.Context, f *os.File, info Info, fm Format, mode, bg, out string) error {
	W, H := fm.Width, fm.Height
	var vf string
	switch mode {
	case "crop":
		vf = fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,setsar=1", W, H, W, H)
	case "bars":
		vf = fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=%s,setsar=1", W, H, W, H, bg)
	default:
		vf = fmt.Sprintf("split[a][b];[a]scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,gblur=sigma=40,eq=brightness=-0.06[bg];"+
			"[b]scale=%d:%d:force_original_aspect_ratio=decrease[fg];[bg][fg]overlay=(W-w)/2:(H-h)/2,setsar=1", W, H, W, H, W, H)
	}
	args := append(base(), in(0)...)
	args = append(args, "-filter_complex", "[0:v:0]"+vf+",format=yuv420p[v]", "-map", "[v]")
	if info.HasAudio {
		args = append(args, "-map", "0:a:0")
	}
	args = append(append(args, videoOut("18")...), "-y", out)
	_, _, err := run(ctx, m.FFmpeg, args, []*os.File{f})
	return err
}

// CaptionStyle is how burnt-in captions look.
type CaptionStyle string

// Caption styles.
const (
	CaptionsBottom CaptionStyle = "bottom" // classic subtitles low in the frame
	CaptionsShort  CaptionStyle = "short"  // big bold lines above the lower interface of a vertical feed
)

// Captions burns subtitles (an .srt or .ass file at subs, in a directory the caller owns) into f.
func (m Media) Captions(ctx context.Context, f *os.File, info Info, subs, fontsDir string, style CaptionStyle, out string) error {
	size, margin := 22, 28
	if style == CaptionsShort {
		size, margin = 15, 110
		if info.Width > info.Height {
			size, margin = 26, 40
		}
	}
	force := fmt.Sprintf("FontName=DejaVu Sans,FontSize=%d,Bold=1,PrimaryColour=&H00FFFFFF,OutlineColour=&H00000000,BorderStyle=1,Outline=2,Shadow=0,MarginV=%d,Alignment=2", size, margin)
	vf := "subtitles=filename=" + filterPath(subs) + ":fontsdir=" + filterPath(fontsDir)
	if strings.EqualFold(filepath.Ext(subs), ".srt") {
		vf += ":force_style='" + force + "'"
	}
	args := append(base(), in(0)...)
	args = append(args, "-vf", vf+",format=yuv420p", "-map", "0:v:0")
	if info.HasAudio {
		args = append(args, "-map", "0:a:0")
	}
	args = append(append(args, videoOut("18")...), "-y", out)
	_, _, err := run(ctx, m.FFmpeg, args, []*os.File{f})
	return err
}

// filterPath quotes a path the engine itself made for a filter argument.
func filterPath(p string) string {
	r := strings.NewReplacer("\\", "/", ":", "\\:", "'", "\\'", ",", "\\,", "[", "\\[", "]", "\\]", ";", "\\;")
	return r.Replace(filepath.ToSlash(p))
}

// Track is one sound of a mix.
type Track struct {
	// Input is the index of the file among the inputs of the mix (the video is input 0).
	Input int
	At    float64 // start in the film, seconds
	Gain  float64 // dB
	// Music lowers itself under the other tracks (ducking).
	Music   bool
	FadeIn  float64
	FadeOut float64
	Loop    bool
	// Trim takes only the first seconds of the sound (zero: all of it).
	Trim float64
}

// Mix lays the tracks under the picture of video and brings the result to the loudness target (LUFS) with a true peak of at
// most -1.5 dBTP. keep keeps the sound the video already has as one more track.
func (m Media) Mix(ctx context.Context, files []*os.File, video Info, tracks []Track, keep bool, target float64, out string) error {
	if !video.HasVideo {
		return errors.New("the first file has no picture")
	}
	dur := sec(video.Duration)
	var args []string
	args = append(args, base()...)
	for i := range files {
		args = append(args, in(i)...)
	}
	var fc, voices, music []string
	for i, t := range tracks {
		chain := fmt.Sprintf("[%d:a:0]", t.Input)
		if t.Loop {
			chain += "aloop=loop=-1:size=2147483647,"
		}
		parts := []string{"aresample=48000", "aformat=channel_layouts=stereo"}
		if t.Trim > 0 {
			parts = append(parts, "atrim=0:"+sec(t.Trim), "asetpts=PTS-STARTPTS")
		} else if t.Loop {
			parts = append(parts, "atrim=0:"+sec(max(0, video.Duration-t.At)), "asetpts=PTS-STARTPTS")
		}
		if t.FadeIn > 0 {
			parts = append(parts, "afade=t=in:d="+sec(t.FadeIn))
		}
		if t.FadeOut > 0 {
			end := video.Duration - t.At
			if t.Trim > 0 {
				end = min(end, t.Trim)
			}
			parts = append(parts, fmt.Sprintf("afade=t=out:st=%s:d=%s", sec(max(0, end-t.FadeOut)), sec(t.FadeOut)))
		}
		parts = append(parts, fmt.Sprintf("volume=%sdB", strconv.FormatFloat(t.Gain, 'f', 2, 64)))
		if t.At > 0 {
			ms := strconv.Itoa(int(math.Round(t.At * 1000)))
			parts = append(parts, "adelay="+ms+"|"+ms)
		}
		label := fmt.Sprintf("t%d", i)
		fc = append(fc, chain+strings.Join(parts, ",")+"["+label+"]")
		if t.Music {
			music = append(music, label)
		} else {
			voices = append(voices, label)
		}
	}
	if keep && video.HasAudio {
		fc = append(fc, "[0:a:0]aresample=48000,aformat=channel_layouts=stereo[orig]")
		voices = append(voices, "orig")
	}
	if len(voices)+len(music) == 0 {
		return errors.New("the mix has no sound")
	}
	sum := func(labels []string, name string) string {
		if len(labels) == 1 {
			fc = append(fc, "["+labels[0]+"]anull["+name+"]")
			return name
		}
		var b strings.Builder
		for _, l := range labels {
			b.WriteString("[" + l + "]")
		}
		fc = append(fc, fmt.Sprintf("%samix=inputs=%d:duration=longest:normalize=0[%s]", b.String(), len(labels), name))
		return name
	}
	var final string
	switch {
	case len(music) > 0 && len(voices) > 0:
		v := sum(voices, "vox")
		mu := sum(music, "mus")
		fc = append(fc, "["+v+"]asplit=2[voxa][voxb]",
			"["+mu+"][voxb]sidechaincompress=threshold=0.03:ratio=8:attack=20:release=400[ducked]",
			"[voxa][ducked]amix=inputs=2:duration=longest:normalize=0[pre]")
		final = "pre"
	case len(music) > 0:
		final = sum(music, "pre")
	default:
		final = sum(voices, "pre")
	}
	fc = append(fc, fmt.Sprintf("[%s]apad,atrim=0:%s,loudnorm=I=%s:TP=-1.5:LRA=11,aresample=48000[aout]", final, dur, strconv.FormatFloat(target, 'f', 1, 64)))
	args = append(args, "-filter_complex", strings.Join(fc, ";"), "-map", "0:v:0", "-map", "[aout]", "-c:v", "copy",
		"-c:a", "aac", "-b:a", "192k", "-ar", "48000", "-movflags", "+faststart", "-t", dur, "-y", out)
	_, _, err := run(ctx, m.FFmpeg, args, files)
	return err
}

// Sounds returns the effects Sound can make, with what each is for, in Russian as the owner reads them.
func Sounds() map[string]string {
	return map[string]string{
		"click":  "короткий щелчок мыши или выключателя",
		"keys":   "серия нажатий клавиатуры",
		"pop":    "мягкий хлопок для появления элемента",
		"whoosh": "свист перехода или быстрого движения",
		"ding":   "звонок успеха или раскрытия",
		"thud":   "низкий удар для развязки или удара",
		"bed":    "спокойная музыкальная подложка (медленный аккорд), под голос с повтором",
		"room":   "тихий фон комнаты вместо мёртвой тишины",
	}
}

// Sound makes one effect of seconds into out (a .wav).
func (m Media) Sound(ctx context.Context, kind string, seconds float64, out string) error {
	d := sec(seconds)
	var src string
	switch kind {
	case "click":
		src = "aevalsrc='(random(0)*2-1)*exp(-t*300)*0.9':d=" + d + ",highpass=f=1500"
	case "keys":
		src = "aevalsrc='(random(0)*2-1)*exp(-mod(t,0.09+0.03*sin(t*7))*260)*0.55':d=" + d + ",highpass=f=900,lowpass=f=7000"
	case "pop":
		src = "aevalsrc='sin(2*PI*(500+900*exp(-t*40))*t)*exp(-t*28)*0.8':d=" + d
	case "whoosh":
		src = "anoisesrc=d=" + d + ":c=pink:a=0.8,bandpass=f=1400:w=1800,afade=t=in:d=" + sec(seconds*0.55) + ",afade=t=out:st=" + sec(seconds*0.55) + ":d=" + sec(seconds*0.45)
	case "ding":
		src = "aevalsrc='(sin(2*PI*1318*t)+0.5*sin(2*PI*2636*t)+0.25*sin(2*PI*3954*t))*exp(-t*3.2)*0.45':d=" + d
	case "thud":
		src = "aevalsrc='sin(2*PI*(55+80*exp(-t*18))*t)*exp(-t*9)*0.95':d=" + d + ",lowpass=f=400"
	case "bed":
		src = "aevalsrc='0.10*(sin(2*PI*220*t)+sin(2*PI*277.18*t)+sin(2*PI*329.63*t)+0.6*sin(2*PI*110*t))*(0.75+0.25*sin(2*PI*0.18*t))':d=" + d +
			",lowpass=f=1800,aecho=0.8:0.7:60|120:0.3|0.2,afade=t=in:d=1.5,afade=t=out:st=" + sec(max(0, seconds-1.5)) + ":d=1.5"
	case "room":
		src = "anoisesrc=d=" + d + ":c=brown:a=0.02,lowpass=f=700"
	default:
		keys := make([]string, 0, len(Sounds()))
		for k := range Sounds() {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return fmt.Errorf("no sound %q; known: %s", kind, strings.Join(keys, ", "))
	}
	args := append(base(), "-f", "lavfi", "-i", src, "-ac", "2", "-ar", "48000", "-c:a", "pcm_s16le", "-y", out)
	_, _, err := run(ctx, m.FFmpeg, args, nil)
	return err
}

// Encode turns a sound into .wav, .mp3 or .m4a by the extension of out.
func (m Media) Encode(ctx context.Context, f *os.File, out string) error {
	args := append(base(), in(0)...)
	args = append(args, "-vn", "-ar", "48000")
	switch strings.ToLower(filepath.Ext(out)) {
	case ".mp3":
		args = append(args, "-c:a", "libmp3lame", "-q:a", "2")
	case ".m4a":
		args = append(args, "-c:a", "aac", "-b:a", "192k")
	default:
		args = append(args, "-c:a", "pcm_s16le")
	}
	_, _, err := run(ctx, m.FFmpeg, append(args, "-y", out), []*os.File{f})
	return err
}
