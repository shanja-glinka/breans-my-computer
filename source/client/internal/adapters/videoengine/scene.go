package videoengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/fastschema/qjs"
)

// A scene is a JavaScript file that draws a film frame by frame (D-196). It defines
//
//	const scene = {width, height, fps, duration, background, grain, fonts}
//	function frame(index) { return '<svg …>…</svg>' }
//	function hold(index) { return index }   // optional: index, or hold(index-1) to show the previous frame again
//
// and may call readJSON(name), readText(name) and imageURL(name) for files beside it, and measureText(text, size, family,
// weight, style) for the width in pixels of a line of text in an embedded font. It runs in QuickJS compiled to
// WebAssembly: it sees no file of the computer (its file system is an empty private directory), no network, no process, no
// environment; memory and stack are bounded and the command that runs it has a time limit.

// Scene limits.
const (
	MaxSceneBytes = 2 << 20
	MaxDataBytes  = 16 << 20
	MaxDuration   = 600.0
	MaxFPS        = 60
	sceneMemory   = 256 << 20
	sceneStack    = 4 << 20
	maxSceneFonts = 8
	maxSVGBytes   = 32 << 20
)

// Files reads the files a scene names, relative to its own directory; the caller decides where that is and what may be read.
type Files interface {
	Read(name string, limit int64) ([]byte, error)
}

// Settings are what a scene declares about its film.
type Settings struct {
	Width      int      `json:"width"`
	Height     int      `json:"height"`
	FPS        float64  `json:"fps"`
	Duration   float64  `json:"duration"`
	Background string   `json:"background"`
	Grain      float64  `json:"grain"`
	Fonts      []string `json:"fonts"`
}

// Frames is the number of frames of the film.
func (s Settings) Frames() int { return int(math.Ceil(s.Duration*s.FPS - 1e-9)) }

// BackgroundRGB is the background as 0xRRGGBB (white when not set).
func (s Settings) BackgroundRGB() uint32 {
	v, err := parseColor(s.Background)
	if err != nil {
		return 0xffffff
	}
	return v
}

func parseColor(c string) (uint32, error) {
	c = strings.TrimSpace(c)
	if c == "" {
		return 0xffffff, nil
	}
	h, ok := strings.CutPrefix(c, "#")
	if !ok || (len(h) != 3 && len(h) != 6) {
		return 0, fmt.Errorf("background %q is not #rgb or #rrggbb", c)
	}
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("background %q is not #rgb or #rrggbb", c)
	}
	return uint32(v), nil
}

func (s Settings) check() error {
	switch {
	case s.Width < 16 || s.Height < 16 || s.Width > MaxFrameSide || s.Height > MaxFrameSide:
		return fmt.Errorf("scene.width and scene.height must be 16..%d, got %dx%d", MaxFrameSide, s.Width, s.Height)
	case s.Width%2 != 0 || s.Height%2 != 0:
		return fmt.Errorf("scene.width and scene.height must be even (H.264 4:2:0), got %dx%d", s.Width, s.Height)
	case s.FPS < 1 || s.FPS > MaxFPS:
		return fmt.Errorf("scene.fps must be 1..%d, got %v", MaxFPS, s.FPS)
	case s.Duration <= 0 || s.Duration > MaxDuration:
		return fmt.Errorf("scene.duration must be above 0 and at most %v seconds, got %v", MaxDuration, s.Duration)
	case s.Grain < 0 || s.Grain > 30:
		return fmt.Errorf("scene.grain must be 0..30, got %v", s.Grain)
	case len(s.Fonts) > maxSceneFonts:
		return fmt.Errorf("scene.fonts names at most %d files", maxSceneFonts)
	}
	_, err := parseColor(s.Background)
	return err
}

// newRuntimeMu serialises the creation of QuickJS runtimes: the library compiles its module once per process.
var newRuntimeMu sync.Mutex //nolint:gochecknoglobals // guards a process-wide cache of the library

// Scene is one evaluated scene; it is not safe for concurrent use: each worker loads its own.
type Scene struct {
	rt       *qjs.Runtime
	dir      string
	Settings Settings
	hasHold  bool
}

// SceneError is a fault of the scene itself (its code or its declaration), as opposed to a fault of the computer.
type SceneError struct{ Msg string }

func (e *SceneError) Error() string { return e.Msg }

func sceneErr(format string, args ...any) error {
	return &SceneError{Msg: fmt.Sprintf(format, args...)}
}

// LoadScene evaluates src (named name in messages) with files for readJSON, readText and imageURL.
func LoadScene(ctx context.Context, name string, src []byte, files Files) (s *Scene, err error) {
	if len(src) > MaxSceneBytes {
		return nil, sceneErr("the scene is larger than %d bytes", MaxSceneBytes)
	}
	dir, err := os.MkdirTemp("", "breans-scene-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			err = sceneErr("%s: %v", name, r)
		}
		if err != nil {
			if s != nil && s.rt != nil {
				s.rt.Close()
			}
			_ = os.RemoveAll(dir)
			s = nil
		}
	}()
	newRuntimeMu.Lock()
	rt, err := qjs.New(qjs.Option{
		CWD: dir, Context: ctx, CloseOnContextDone: true,
		MemoryLimit: sceneMemory, MaxStackSize: sceneStack,
		Stdout: discard{}, Stderr: discard{},
	})
	newRuntimeMu.Unlock()
	if err != nil {
		return nil, err
	}
	s = &Scene{rt: rt, dir: dir}
	c := rt.Context()
	var readErr error
	reader := func(kind string) qjs.Function {
		return func(this *qjs.This) (*qjs.Value, error) {
			args := this.Args()
			if len(args) != 1 || !args[0].IsString() {
				return nil, fmt.Errorf("%s(name) takes one file name", kind)
			}
			rel := args[0].String()
			if err := checkRel(rel); err != nil {
				return nil, err
			}
			data, err := files.Read(rel, MaxDataBytes)
			if err != nil {
				readErr = err
				return nil, fmt.Errorf("%s(%q): %w", kind, rel, err)
			}
			switch kind {
			case "readJSON":
				if !json.Valid(data) {
					return nil, fmt.Errorf("readJSON(%q): the file is not JSON", rel)
				}
				return this.Context().ParseJSON(string(data)), nil
			case "readText":
				return this.Context().NewString(string(data)), nil
			default:
				mime, ok := imageMIME(rel, data)
				if !ok {
					return nil, fmt.Errorf("imageURL(%q): only .png, .jpg, .jpeg, .svg and .webp images", rel)
				}
				return this.Context().NewString("data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)), nil
			}
		}
	}
	c.SetFunc("measureText", func(this *qjs.This) (*qjs.Value, error) {
		args := this.Args()
		if len(args) < 2 || !args[0].IsString() || !args[1].IsNumber() {
			return nil, errors.New("measureText(text, size, family, weight, style) takes a text and a size")
		}
		family, bold, italic := "DejaVu Sans", false, false
		if len(args) > 2 && args[2].IsString() {
			family = args[2].String()
		}
		if len(args) > 3 {
			w := args[3].String()
			bold = w == "bold" || w == "700" || w == "800" || w == "900"
		}
		if len(args) > 4 && args[4].IsString() {
			italic = args[4].String() == "italic" || args[4].String() == "oblique"
		}
		return this.Context().NewFloat64(MeasureText(args[0].String(), family, args[1].Float64(), bold, italic)), nil
	})
	c.SetFunc("readJSON", reader("readJSON"))
	c.SetFunc("readText", reader("readText"))
	c.SetFunc("imageURL", reader("imageURL"))
	// The runtime puts the std, os and bjson modules of QuickJS on the global object; they go before the scene runs a line, so
	// even its top level reaches only the readers above (the empty directory mounted for the runtime stays unreachable too).
	pre, err := c.Eval("sandbox.js", qjs.Code("delete globalThis.std; delete globalThis.os; delete globalThis.bjson; typeof std + typeof os + typeof bjson"))
	if err != nil {
		return nil, err
	}
	gone := pre.String() == "undefinedundefinedundefined"
	pre.Free()
	if !gone {
		return nil, errors.New("videoengine: the sandbox could not remove the std, os and bjson modules")
	}
	v, err := c.Eval(name, qjs.Code(string(src)+"\n;JSON.stringify({scene: typeof scene === 'object' && scene ? scene : null, frame: typeof frame === 'function', hold: typeof hold === 'function'})"))
	if err != nil {
		if readErr != nil {
			return nil, readErr
		}
		return nil, sceneErr("%s", cleanJSError(err))
	}
	var decl struct {
		Scene *Settings `json:"scene"`
		Frame bool      `json:"frame"`
		Hold  bool      `json:"hold"`
	}
	raw := v.String()
	v.Free()
	if err := json.Unmarshal([]byte(raw), &decl); err != nil {
		return nil, sceneErr("the scene object is not plain data: %v", err)
	}
	if decl.Scene == nil {
		return nil, sceneErr("the scene defines no object \"scene\" = {width, height, fps, duration}")
	}
	if !decl.Frame {
		return nil, sceneErr("the scene defines no function frame(index) returning SVG")
	}
	if err := decl.Scene.check(); err != nil {
		return nil, sceneErr("%v", err)
	}
	s.Settings, s.hasHold = *decl.Scene, decl.Hold
	return s, nil
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Close releases the scene.
func (s *Scene) Close() {
	if s == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		s.rt.Close()
	}()
	_ = os.RemoveAll(s.dir)
}

// Frame returns the SVG of frame index.
func (s *Scene) Frame(index int) (svg []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = sceneErr("frame(%d): %v", index, r)
		}
	}()
	v, err := s.rt.Context().Eval("frame.js", qjs.Code("String(frame("+strconv.Itoa(index)+"))"))
	if err != nil {
		return nil, sceneErr("frame(%d): %s", index, cleanJSError(err))
	}
	out := v.String()
	v.Free()
	if len(out) > maxSVGBytes {
		return nil, sceneErr("frame(%d) returned more than %d bytes", index, maxSVGBytes)
	}
	if !strings.Contains(out, "<svg") {
		return nil, sceneErr("frame(%d) returned no <svg> document", index)
	}
	return []byte(out), nil
}

// Holds returns for every frame the frame shown in its place: the frame itself, or the one shown before it. A scene without
// hold draws every frame.
func (s *Scene) Holds() (holds []int, err error) {
	n := s.Settings.Frames()
	holds = make([]int, n)
	for i := range holds {
		holds[i] = i
	}
	if !s.hasHold {
		return holds, nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = sceneErr("hold: %v", r)
		}
	}()
	v, err := s.rt.Context().Eval("hold.js", qjs.Code("JSON.stringify(Array.from({length:"+strconv.Itoa(n)+"},(_,i)=>hold(i)))"))
	if err != nil {
		return nil, sceneErr("hold: %s", cleanJSError(err))
	}
	raw := v.String()
	v.Free()
	var got []float64
	if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got) != n {
		return nil, sceneErr("hold(index) must return a frame number for every frame")
	}
	for i, h := range got {
		switch {
		case h == float64(i):
		case i > 0 && h == float64(holds[i-1]):
			holds[i] = holds[i-1]
		default:
			return nil, sceneErr("hold(%d) returned %v: it must return %d or the frame shown before (%d)", i, h, i, holdsPrev(holds, i))
		}
	}
	return holds, nil
}

func holdsPrev(h []int, i int) int {
	if i == 0 {
		return 0
	}
	return h[i-1]
}

func cleanJSError(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "\nstack:"); i >= 0 {
		msg = msg[:i]
	}
	msg = strings.TrimSpace(msg)
	if len(msg) > 1500 {
		msg = msg[:1500] + "…"
	}
	return msg
}

// checkRel accepts a name of a file beside the scene: relative, forward slashes, no "..", no hidden component.
func checkRel(rel string) error {
	if rel == "" || len(rel) > 512 || strings.ContainsAny(rel, "\\\x00") || strings.HasPrefix(rel, "/") {
		return errors.New("the name must be a relative path with forward slashes")
	}
	for part := range strings.SplitSeq(rel, "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return fmt.Errorf("the name %q has an empty, hidden or parent component", rel)
		}
	}
	if path.Clean(rel) != rel {
		return fmt.Errorf("the name %q is not clean", rel)
	}
	return nil
}

func imageMIME(name string, data []byte) (string, bool) {
	switch strings.ToLower(path.Ext(name)) {
	case ".png":
		return "image/png", len(data) > 8 && string(data[1:4]) == "PNG"
	case ".jpg", ".jpeg":
		return "image/jpeg", len(data) > 3 && data[0] == 0xff && data[1] == 0xd8
	case ".webp":
		return "image/webp", len(data) > 12 && string(data[8:12]) == "WEBP"
	case ".svg":
		return "image/svg+xml", true
	}
	return "", false
}
