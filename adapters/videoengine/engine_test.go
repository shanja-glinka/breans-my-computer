package videoengine

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadProbe evaluates a scene of one second at 2 fps with the given body and fails the test when it does not load.
func loadProbe(t *testing.T, body string, files Files) *Scene {
	t.Helper()
	src := "const scene={width:64,height:64,fps:2,duration:1};\n" + body
	s, err := LoadScene(context.Background(), "probe.js", []byte(src), files)
	if err != nil {
		t.Fatalf("the probe scene: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

// A scene reaches no file of the computer, no module of the standard library of QuickJS and no network: what it reads comes
// only through readJSON, readText and imageURL from the files of its own directory, by a clean relative name (D-196).
func TestASceneReachesNothingButItsFiles(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := `
const reach = [];
for (const g of ['std', 'os', 'bjson', 'require', 'process', 'fetch', 'XMLHttpRequest', 'WebAssembly']) {
  if (typeof globalThis[g] !== 'undefined') reach.push(g);
}
let imported = 'no';
import('os').then(() => { imported = 'yes'; }, () => { imported = 'refused'; });
function frame(i) { return '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><!--' + reach.join(',') + '|' + imported + '--></svg>'; }
`
	s := loadProbe(t, probe, mapFiles{})
	svg, err := s.Frame(0)
	if err != nil {
		t.Fatal(err)
	}
	got := string(svg)
	if !strings.Contains(got, "<!--|") || strings.Contains(got, "|yes") {
		t.Fatalf("the scene reached more than its files: %s", got)
	}
	for _, name := range []string{"../x.json", "/etc/passwd", secret, "a/../b.json", ".hidden.json", "a\\b.json", ""} {
		_, err := LoadScene(context.Background(), "probe.js", []byte("const scene={width:64,height:64,fps:2,duration:1}; readText("+jsString(name)+"); function frame(i){return ''}"), mapFiles{name: []byte("SECRET")})
		if err == nil {
			t.Errorf("readText(%q) was allowed", name)
		}
	}
	if _, err := LoadScene(context.Background(), "probe.js", []byte("const scene={width:64,height:64,fps:2,duration:1}; const d=readJSON('data/a.json'); function frame(i){return ''}"), mapFiles{"data/a.json": []byte("{\"a\":1}")}); err != nil {
		t.Errorf("a clean name beside the scene is refused: %v", err)
	}
}

func jsString(s string) string {
	return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(s) + "'"
}

// hold(i) may only repeat the frame shown before: anything else would make a film whose frames depend on the order of drawing.
func TestHoldMayOnlyRepeatTheFrameShownBefore(t *testing.T) {
	s := loadProbe(t, "function frame(i){return ''} function hold(i){ return i - i % 2; }", mapFiles{})
	holds, err := s.Holds()
	if err != nil || len(holds) != 2 || holds[0] != 0 || holds[1] != 0 {
		t.Fatalf("on twos: %v %v", holds, err)
	}
	bad := loadProbe(t, "function frame(i){return ''} function hold(i){ return i + 1; }", mapFiles{})
	if _, err := bad.Holds(); err == nil {
		t.Fatal("hold returning a later frame was accepted")
	}
}

// What a scene declares is checked before any frame is drawn: an odd size, a frame rate or a length out of range is refused.
func TestTheSceneSettingsAreChecked(t *testing.T) {
	for _, decl := range []string{
		"{width:63,height:64,fps:2,duration:1}",
		"{width:64,height:64,fps:0,duration:1}",
		"{width:64,height:64,fps:2,duration:601}",
		"{width:4000,height:64,fps:2,duration:1}",
	} {
		if _, err := LoadScene(context.Background(), "s.js", []byte("const scene="+decl+"; function frame(i){return ''}"), mapFiles{}); err == nil {
			t.Errorf("%s was accepted", decl)
		}
	}
	for c, want := range map[string]uint32{"": 0xffffff, "#abc": 0xaabbcc, "#102030": 0x102030} {
		if got, err := parseColor(c); err != nil || got != want {
			t.Errorf("parseColor(%q) = %x, %v", c, got, err)
		}
	}
	for _, c := range []string{"red", "#12", "#gggggg"} {
		if _, err := parseColor(c); err == nil {
			t.Errorf("parseColor(%q) was accepted", c)
		}
	}
}

// The installation downloads only over HTTPS from the hosts of its pins, also after a redirect.
func TestDownloadsReachOnlyThePinnedHosts(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://ffmpeg.martin-riedl.de/x.zip":             true,
		"https://github.com/k2-fsa/sherpa-onnx/releases/x": true,
		"https://release-assets.githubusercontent.com/x":   true,
		"http://github.com/x":                              false,
		"https://github.com:8443/x":                        false,
		"https://user:pw@github.com/x":                     false,
		"https://github.com.evil.example/x":                false,
		"https://example.com/x":                            false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := allowedURL(u) == nil; got != ok {
			t.Errorf("%s allowed=%v, want %v", raw, got, ok)
		}
	}
	for _, target := range Targets() {
		archives, ok := Pins(target)
		if !ok || len(archives) == 0 {
			t.Fatalf("no pins for %s", target)
		}
		var ffmpeg, speech bool
		for _, a := range archives {
			u, err := url.Parse(a.URL)
			if err != nil || allowedURL(u) != nil || len(a.SHA256) != 64 || a.Size <= 0 || (a.Kind != "zip" && a.Kind != "tar.bz2") {
				t.Errorf("%s: the pin %s is not a pinned HTTPS download", target, a.URL)
			}
			for _, m := range a.Members {
				if len(m.SHA256) != 64 || m.To == "" || filepath.IsAbs(m.To) || strings.Contains(m.To, "..") {
					t.Errorf("%s: the member %s of %s", target, m.To, a.URL)
				}
				ffmpeg = ffmpeg || m.To == "bin/ffmpeg"
				speech = speech || strings.HasPrefix(m.To, "bin/sherpa-onnx")
			}
		}
		if !ffmpeg || !speech {
			t.Errorf("%s: ffmpeg %v, the voice program %v", target, ffmpeg, speech)
		}
	}
	if _, ok := Pins("windows-amd64"); ok {
		t.Error("windows has pins, but there is no Windows host")
	}
}

// Subtitles keep each caption within the width and share the time of a line by the length of its parts.
func TestSubtitlesSplitALongLine(t *testing.T) {
	got := SRT([]Spoken{{Text: "one two three four five six", Start: 1, End: 3}}, 10)
	if !strings.HasPrefix(got, "1\n00:00:01,000 --> ") || strings.Count(got, " --> ") != 3 {
		t.Fatalf("srt:\n%s", got)
	}
	for _, c := range splitCaption("Каждый помощник экономит Фрэнку пять минут", 16) {
		if len([]rune(c)) > 16 {
			t.Errorf("the caption %q is wider than 16", c)
		}
	}
}
