package videoengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"

	"golang.org/x/image/draw"
)

// Job is one rendering of a scene.
type Job struct {
	Name   string
	Source []byte
	Files  Files
	// From and To bound the part of the film in seconds; To zero is the end.
	From, To float64
	// Workers is the number of scenes drawing at once; zero chooses by the processors of the computer.
	Workers int
	// Deadline stops the drawing; the film then ends at the last whole frame drawn before it. Zero means none.
	Deadline time.Time
	CacheDir string
}

// Result tells what a rendering made.
type Result struct {
	Settings Settings
	// From and To are the seconds the output covers; Complete reports that it reached the end asked for.
	From, To float64
	Frames   int
	Drawn    int
	Complete bool
	Elapsed  time.Duration
}

// workers picks the number of drawing workers.
func (j Job) workers() int {
	if j.Workers > 0 {
		return min(j.Workers, 16)
	}
	return max(1, min(runtime.NumCPU()-1, 8))
}

// drawer is one worker: a scene and a raster of its own.
type drawer struct {
	scene  *Scene
	raster *Raster
}

func (d drawer) close(ctx context.Context) {
	d.scene.Close()
	if d.raster != nil {
		_ = d.raster.Close(ctx)
	}
}

func (d drawer) draw(ctx context.Context, index int) ([]byte, error) {
	svg, err := d.scene.Frame(index)
	if err != nil {
		return nil, err
	}
	px, err := d.raster.Render(ctx, svg, d.scene.Settings.Width, d.scene.Settings.Height, d.scene.Settings.BackgroundRGB())
	if err != nil {
		return nil, sceneErr("frame(%d): the SVG does not draw: %v", index, err)
	}
	return px, nil
}

// Studio draws scenes with one compiled rasterizer.
type Studio struct {
	engine *Engine
}

// NewStudio compiles the rasterizer; cacheDir keeps the compiled code between runs.
func NewStudio(ctx context.Context, cacheDir string) (*Studio, error) {
	e, err := NewEngine(ctx, cacheDir)
	if err != nil {
		return nil, err
	}
	return &Studio{engine: e}, nil
}

// Close releases the studio.
func (s *Studio) Close(ctx context.Context) error { return s.engine.Close(ctx) }

func (s *Studio) newDrawer(ctx context.Context, j Job) (drawer, error) {
	sc, err := LoadScene(ctx, j.Name, j.Source, j.Files)
	if err != nil {
		return drawer{}, err
	}
	var extra [][]byte
	for _, f := range sc.Settings.Fonts {
		if err := checkRel(f); err != nil {
			sc.Close()
			return drawer{}, sceneErr("scene.fonts: %v", err)
		}
		b, err := j.Files.Read(f, MaxDataBytes)
		if err != nil {
			sc.Close()
			return drawer{}, err
		}
		extra = append(extra, b)
	}
	r, err := s.engine.NewRaster(ctx, extra)
	if err != nil {
		sc.Close()
		return drawer{}, err
	}
	return drawer{scene: sc, raster: r}, nil
}

// Inspect evaluates the scene and returns what it declares.
func (s *Studio) Inspect(ctx context.Context, j Job) (Settings, error) {
	sc, err := LoadScene(ctx, j.Name, j.Source, j.Files)
	if err != nil {
		return Settings{}, err
	}
	defer sc.Close()
	return sc.Settings, nil
}

// Still draws the frames at the given seconds and returns them as images, with the settings of the scene.
func (s *Studio) Still(ctx context.Context, j Job, at []float64) ([]*image.RGBA, Settings, error) {
	d, err := s.newDrawer(ctx, j)
	if err != nil {
		return nil, Settings{}, err
	}
	defer d.close(ctx)
	st := d.scene.Settings
	var out []*image.RGBA
	for _, t := range at {
		idx := FrameAt(st, t)
		px, err := d.draw(ctx, idx)
		if err != nil {
			return nil, st, err
		}
		out = append(out, &image.RGBA{Pix: px, Stride: st.Width * 4, Rect: image.Rect(0, 0, st.Width, st.Height)})
	}
	return out, st, nil
}

// FrameAt is the frame shown at second t, inside the film.
func FrameAt(st Settings, t float64) int {
	return max(0, min(st.Frames()-1, int(math.Floor(t*st.FPS+1e-6))))
}

// Render draws the scene and encodes it with ffmpeg into output (an .mp4 the caller owns), without sound.
func (s *Studio) Render(ctx context.Context, j Job, ffmpeg, output string) (Result, error) {
	start := time.Now()
	// The scenes draw under work; it ends when the writer has what it needs, while ffmpeg finishes under ctx.
	work, stopWork := context.WithCancel(ctx)
	defer stopWork()
	first, err := s.newDrawer(work, j)
	if err != nil {
		return Result{}, err
	}
	st := first.scene.Settings
	holds, err := first.scene.Holds()
	if err != nil {
		first.close(work)
		return Result{}, err
	}
	total := st.Frames()
	a := FrameAt(st, j.From)
	b := total
	if j.To > 0 {
		b = max(a+1, min(total, int(math.Ceil(j.To*st.FPS-1e-6))))
	}
	if j.From < 0 || j.From >= st.Duration || (j.To > 0 && j.To <= j.From) {
		first.close(work)
		return Result{}, sceneErr("the part %v..%v is outside the film of %v seconds", j.From, j.To, st.Duration)
	}
	// The frames to draw: the first of the part, and every frame that is not a hold of the one before.
	var unique []int
	for i := a; i < b; i++ {
		if i == a || holds[i] == i {
			unique = append(unique, i)
		}
	}
	n := min(j.workers(), len(unique))
	drawers := []drawer{first}
	defer func() {
		for _, d := range drawers {
			d.close(work)
		}
	}()
	var mu sync.Mutex
	var startErr error
	var wg sync.WaitGroup
	for range n - 1 {
		wg.Go(func() {
			d, err := s.newDrawer(work, j)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				startErr = err
				return
			}
			drawers = append(drawers, d)
		})
	}
	wg.Wait()
	if startErr != nil && len(drawers) == 0 {
		return Result{}, startErr
	}

	args := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "rgba",
		"-s", strconv.Itoa(st.Width) + "x" + strconv.Itoa(st.Height), "-framerate", strconv.FormatFloat(st.FPS, 'f', -1, 64),
		"-i", "pipe:0",
	}
	vf := "format=yuv420p"
	if st.Grain > 0 {
		vf = "noise=alls=" + strconv.FormatFloat(st.Grain, 'f', 1, 64) + ":allf=t+u," + vf
	}
	args = append(args, "-vf", vf, "-c:v", "libx264", "-preset", "medium", "-crf", "18", "-pix_fmt", "yuv420p",
		"-movflags", "+faststart", "-y", output)
	cmd := exec.CommandContext(ctx, ffmpeg, args...) //nolint:gosec // ffmpeg is the executable of the toolset checked by its sha256 before the run
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("videoengine: ffmpeg does not start: %w", err)
	}

	type done struct {
		px  []byte
		err error
	}
	results := make(map[int]done)
	cond := sync.NewCond(&mu)
	window := make(chan struct{}, 2*len(drawers))
	jobs := make(chan int)
	stopped, finished, lastDispatched := false, false, -1
	go func() {
		defer func() {
			mu.Lock()
			stopped = true
			cond.Broadcast()
			mu.Unlock()
			close(jobs)
		}()
		for _, idx := range unique {
			select {
			case window <- struct{}{}:
			case <-work.Done():
				return
			}
			if !j.Deadline.IsZero() && time.Now().After(j.Deadline) {
				return
			}
			mu.Lock()
			lastDispatched = idx
			mu.Unlock()
			select {
			case jobs <- idx:
			case <-work.Done():
				return
			}
		}
	}()
	var workers sync.WaitGroup
	for _, d := range drawers {
		workers.Go(func() {
			for idx := range jobs {
				px, err := d.draw(work, idx)
				mu.Lock()
				results[idx] = done{px, err}
				cond.Broadcast()
				mu.Unlock()
			}
		})
	}
	go func() {
		workers.Wait()
		mu.Lock()
		finished = true
		cond.Broadcast()
		mu.Unlock()
	}()

	written, drawn := 0, 0
	var last []byte
	var drawErr error
	for i := a; i < b; i++ {
		need := holds[i]
		if i == a {
			need = a
		}
		if need == i {
			mu.Lock()
			r, ok := results[i]
			for !ok && !finished && (!stopped || i <= lastDispatched) {
				cond.Wait()
				r, ok = results[i]
			}
			delete(results, i)
			mu.Unlock()
			if !ok {
				break
			}
			<-window
			if r.err != nil {
				drawErr = r.err
				break
			}
			last = r.px
			drawn++
		}
		if _, err := stdin.Write(last); err != nil {
			drawErr = fmt.Errorf("videoengine: ffmpeg stopped taking frames: %w: %s", err, tailText(stderr.String()))
			break
		}
		written++
	}
	_ = stdin.Close()
	stopWork()
	workers.Wait()
	werr := cmd.Wait()
	if drawErr != nil {
		return Result{}, drawErr
	}
	if werr != nil {
		return Result{}, fmt.Errorf("videoengine: ffmpeg failed: %w: %s", werr, tailText(stderr.String()))
	}
	if written == 0 {
		return Result{}, errors.New("videoengine: no frame was drawn before the time limit")
	}
	return Result{
		Settings: st, From: float64(a) / st.FPS, To: float64(a+written) / st.FPS, Frames: written, Drawn: drawn,
		Complete: a+written == b, Elapsed: time.Since(start),
	}, nil
}

func tailText(s string) string {
	if len(s) > 1200 {
		s = "…" + s[len(s)-1200:]
	}
	return s
}

// EncodePNG encodes an image.
func EncodePNG(w io.Writer, img image.Image) error {
	return (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(w, img)
}

// Sheet lays images out in a grid of cols columns, each scaled to cell width cw, with a thin gap and a caption strip
// drawn by the caller's labels (none here: the caller names the times in text).
func Sheet(images []image.Image, cols, cw int) *image.RGBA {
	if len(images) == 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	b := images[0].Bounds()
	ch := int(math.Round(float64(cw) * float64(b.Dy()) / float64(b.Dx())))
	rows := (len(images) + cols - 1) / cols
	gap := 6
	out := image.NewRGBA(image.Rect(0, 0, cols*cw+(cols+1)*gap, rows*ch+(rows+1)*gap))
	draw.Draw(out, out.Bounds(), &image.Uniform{C: color.RGBA{R: 24, G: 24, B: 24, A: 255}}, image.Point{}, draw.Src)
	for i, img := range images {
		x := gap + (i%cols)*(cw+gap)
		y := gap + (i/cols)*(ch+gap)
		draw.CatmullRom.Scale(out, image.Rect(x, y, x+cw, y+ch), img, img.Bounds(), draw.Src, nil)
	}
	return out
}
