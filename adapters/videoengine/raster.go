package videoengine

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed assets/resvg.wasm assets/fonts/*.ttf assets/fonts/*.otf
var assets embed.FS

// Families returns the font families every scene may name; serif, sans-serif and monospace resolve to the first three.
func Families() []string {
	return []string{"DejaVu Serif", "DejaVu Sans", "DejaVu Sans Mono", "TeX Gyre Schola"}
}

// MaxFrameSide bounds the width and the height of a frame.
const MaxFrameSide = 3840

// Engine holds the compiled rasterizer; it is safe for concurrent use and gives each worker its own [Raster].
type Engine struct {
	runtime wazero.Runtime
	module  wazero.CompiledModule
	fonts   [][]byte
}

// NewEngine compiles the embedded rasterizer. cacheDir, when not empty, keeps the compiled code between runs.
func NewEngine(ctx context.Context, cacheDir string) (*Engine, error) {
	cfg := wazero.NewRuntimeConfig().WithCloseOnContextDone(true)
	if cacheDir != "" {
		if cache, err := wazero.NewCompilationCacheWithDir(cacheDir); err == nil {
			cfg = cfg.WithCompilationCache(cache)
		}
	}
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	code, err := assets.ReadFile("assets/resvg.wasm")
	if err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	mod, err := rt.CompileModule(ctx, code)
	if err != nil {
		_ = rt.Close(ctx)
		return nil, fmt.Errorf("videoengine: the rasterizer does not compile: %w", err)
	}
	var fonts [][]byte
	err = fs.WalkDir(assets, "assets/fonts", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(p, ".ttf") && !strings.HasSuffix(p, ".otf")) {
			return err
		}
		b, err := assets.ReadFile(p)
		fonts = append(fonts, b)
		return err
	})
	if err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	return &Engine{runtime: rt, module: mod, fonts: fonts}, nil
}

// WriteCaptionFonts writes the DejaVu Sans faces into dir for the subtitles filter of ffmpeg.
func WriteCaptionFonts(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, name := range []string{"DejaVuSans.ttf", "DejaVuSans-Bold.ttf"} {
		b, err := assets.ReadFile("assets/fonts/" + name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// Close releases the engine and every raster made by it.
func (e *Engine) Close(ctx context.Context) error { return e.runtime.Close(ctx) }

// Raster is one instance of the rasterizer; it is not safe for concurrent use.
type Raster struct {
	mod api.Module
	mu  sync.Mutex
}

// NewRaster makes an instance with the embedded fonts and extra (the fonts a scene brings).
func (e *Engine) NewRaster(ctx context.Context, extra [][]byte) (*Raster, error) {
	mod, err := e.runtime.InstantiateModule(ctx, e.module, wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize"))
	if err != nil {
		return nil, fmt.Errorf("videoengine: the rasterizer does not start: %w", err)
	}
	r := &Raster{mod: mod}
	for _, f := range append(append([][]byte(nil), e.fonts...), extra...) {
		n, err := r.callBytes(ctx, "rv_font", f)
		if err != nil {
			_ = mod.Close(ctx)
			return nil, err
		}
		if n == 0 {
			_ = mod.Close(ctx)
			return nil, errors.New("videoengine: a font file holds no face")
		}
	}
	for kind, family := range Families()[:3] {
		p, n, err := r.put(ctx, []byte(family))
		if err != nil {
			_ = mod.Close(ctx)
			return nil, err
		}
		if _, err := r.call(ctx, "rv_generic", uint64(kind), uint64(p), uint64(n)); err != nil {
			_ = mod.Close(ctx)
			return nil, err
		}
		_, _ = r.call(ctx, "rv_free", uint64(p), uint64(n))
	}
	return r, nil
}

// Close releases the instance.
func (r *Raster) Close(ctx context.Context) error { return r.mod.Close(ctx) }

// Render draws svg scaled to width x height over the opaque colour bg (0xRRGGBB) and returns RGBA pixels, row by row.
func (r *Raster) Render(ctx context.Context, svg []byte, width, height int, bg uint32) ([]byte, error) {
	if width < 1 || height < 1 || width > MaxFrameSide || height > MaxFrameSide {
		return nil, fmt.Errorf("videoengine: frame size %dx%d is outside 1..%d", width, height, MaxFrameSide)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p, n, err := r.put(ctx, svg)
	if err != nil {
		return nil, err
	}
	status, err := r.call(ctx, "rv_render", uint64(p), uint64(n), uint64(width), uint64(height), uint64(bg&0xffffff))
	_, _ = r.call(ctx, "rv_free", uint64(p), uint64(n))
	if err != nil {
		return nil, err
	}
	out, err := r.out(ctx)
	if err != nil {
		return nil, err
	}
	if status != 0 {
		return nil, fmt.Errorf("videoengine: %s", out)
	}
	if len(out) != width*height*4 {
		return nil, fmt.Errorf("videoengine: the rasterizer returned %d bytes for %dx%d", len(out), width, height)
	}
	return append([]byte(nil), out...), nil
}

func (r *Raster) call(ctx context.Context, name string, args ...uint64) (uint64, error) {
	fn := r.mod.ExportedFunction(name)
	if fn == nil {
		return 0, fmt.Errorf("videoengine: the rasterizer has no %s", name)
	}
	res, err := fn.Call(ctx, args...)
	if err != nil {
		return 0, fmt.Errorf("videoengine: %s: %w", name, err)
	}
	if len(res) == 0 {
		return 0, nil
	}
	return res[0], nil
}

// put copies b into the memory of the rasterizer; a wasm32 module addresses at most 4 GiB, so its pointers and sizes are
// 32-bit.
func (r *Raster) put(ctx context.Context, b []byte) (ptr, size uint32, err error) {
	if uint64(len(b)) > math.MaxUint32 {
		return 0, 0, errors.New("videoengine: the input is too large for the rasterizer")
	}
	p, err := r.call(ctx, "rv_alloc", uint64(len(b)))
	if err != nil {
		return 0, 0, err
	}
	if p > math.MaxUint32 {
		return 0, 0, errors.New("videoengine: the rasterizer returned a pointer out of its memory")
	}
	ptr, size = uint32(p), uint32(len(b)) //nolint:gosec // both were checked against math.MaxUint32 above
	if !r.mod.Memory().Write(ptr, b) {
		return 0, 0, errors.New("videoengine: the rasterizer has no room for the input")
	}
	return ptr, size, nil
}

func (r *Raster) callBytes(ctx context.Context, name string, b []byte) (uint64, error) {
	p, n, err := r.put(ctx, b)
	if err != nil {
		return 0, err
	}
	res, err := r.call(ctx, name, uint64(p), uint64(n))
	_, _ = r.call(ctx, "rv_free", uint64(p), uint64(n))
	return res, err
}

func (r *Raster) out(ctx context.Context) ([]byte, error) {
	p, err := r.call(ctx, "rv_out_ptr")
	if err != nil {
		return nil, err
	}
	n, err := r.call(ctx, "rv_out_len")
	if err != nil {
		return nil, err
	}
	if p > math.MaxUint32 || n > math.MaxUint32 {
		return nil, errors.New("videoengine: the output of the rasterizer is out of its memory")
	}
	b, ok := r.mod.Memory().Read(uint32(p), uint32(n))
	if !ok {
		return nil, errors.New("videoengine: the output of the rasterizer is out of its memory")
	}
	return b, nil
}
