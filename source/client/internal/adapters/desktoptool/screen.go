package desktoptool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/url"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/image/draw"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

var errScreen = errors.New("desktop screen unavailable")

// ScreenAction exposes only a bounded JPEG, fixed input operations and the private viewer link.
func (c *Client) ScreenAction(ctx context.Context, action, data string) (string, error) {
	if action == "remote" {
		if runtime.GOOS != "darwin" {
			return "", errScreen
		}
		raw, err := captureWithDeadline(ctx, c.Env, c.Wrapper, "screen", "prepare")
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(raw)) == "installed" {
			return "installed", nil
		}
		return viewerURL(strings.TrimSpace(string(raw)))
	}
	bin, err := c.Resolve(ctx)
	if err != nil && action == "capture" {
		// A headless server cannot serve a frame. Avoid downloading an executable just to discover this.
		if runtime.GOOS == "linux" {
			if _, session, _ := Environment(ctx, c.Env); session == "absent" {
				return "", clisupport.ErrNoDesktopSession
			}
		}
		bin, err = c.Install(ctx)
	}
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	run := func(args ...string) error {
		buf.Reset()
		if runtime.GOOS != "linux" {
			return Run(ctx, bin, args, c.Env, nil, &buf, io.Discard)
		}
		var diagnostic loaderDiagnostic
		err := Run(ctx, bin, args, c.Env, nil, &buf, &diagnostic)
		return linuxScreenError(err, diagnostic)
	}
	if action == "capture" {
		if err := run("screenshot", "--screen", "0"); err != nil {
			return "", err
		}
		return screenJPEG(buf.Bytes())
	}
	if action == "key" {
		switch data {
		case "return", "tab", "escape", "backspace", "up", "down", "left", "right", "cmd+c", "cmd+v", "cmd+z", "cmd+a", "ctrl+c", "space":
			return "", run("press", "--headed", data)
		default:
			if len(data) != 1 || strings.IndexByte("abcdefghijklmnopqrstuvwxyz0123456789", data[0]) < 0 {
				return "", errScreen
			}
			return "", run("press", "--headed", data)
		}
	}
	if err := run("list-displays"); err != nil {
		return "", err
	}
	args, err := screenPointer(buf.Bytes(), action, data)
	if err != nil {
		return "", err
	}
	return "", run(args...)
}

// Drain stderr and retain only the loader's short prefix. It never leaves this process.
type loaderDiagnostic []byte

func (d *loaderDiagnostic) Write(p []byte) (int, error) {
	*d = append(*d, p[:min(len(p), 4096-len(*d))]...)
	return len(p), nil
}

func linuxScreenError(err error, diagnostic []byte) error {
	if err != nil && (bytes.Contains(diagnostic, []byte("error while loading shared libraries:")) ||
		(bytes.Contains(diagnostic, []byte("GLIBC_")) && bytes.Contains(diagnostic, []byte("not found")))) {
		return clisupport.ErrDesktopRuntime
	}
	return err
}

func viewerURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.HasSuffix(u.Hostname(), ".ts.net") || u.Port() != "7443" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errScreen
	}
	return "https://" + u.Host, nil
}

func screenPointer(raw []byte, action, data string) ([]string, error) {
	var displays struct {
		Data []struct {
			Bounds struct{ Width, Height, X, Y float64 }
		}
	}
	if json.Unmarshal(raw, &displays) != nil || len(displays.Data) == 0 {
		return nil, errScreen
	}
	b := displays.Data[0].Bounds
	x, y, ok := strings.Cut(data, ",")
	px, ex := strconv.Atoi(x)
	py, ey := strconv.Atoi(y)
	if !ok || ex != nil || ey != nil || px < 0 || px > 10000 || py < 0 || py > 10000 || b.Width < 1 || b.Height < 1 {
		return nil, errScreen
	}
	ax := int(b.X) + px*(int(b.Width)-1)/10000
	ay := int(b.Y) + py*(int(b.Height)-1)/10000
	switch action {
	case "click", "right":
		button := "left"
		if action == "right" {
			button = "right"
		}
		return []string{"mouse-click", "--headed", fmt.Sprintf("--xy=%d,%d", ax, ay), "--button", button}, nil
	case "up", "down":
		dy := "3"
		if action == "down" {
			dy = "-3"
		}
		return []string{"mouse-wheel", "--headed", "--x=" + strconv.Itoa(ax), "--y=" + strconv.Itoa(ay), "--dy=" + dy}, nil
	default:
		return nil, errScreen
	}
}

func screenJPEG(raw []byte) (string, error) {
	var shot struct{ Data struct{ Data []byte } }
	if json.Unmarshal(raw, &shot) != nil {
		return "", errScreen
	}
	buf := bytes.NewReader(shot.Data.Data)
	size, err := png.DecodeConfig(buf)
	if err != nil || size.Width < 1 || size.Height < 1 || int64(size.Width)*int64(size.Height) > 40_000_000 {
		return "", errScreen
	}
	src, err := png.Decode(bytes.NewReader(shot.Data.Data))
	if err != nil {
		return "", err
	}
	width := min(size.Width, 1440)
	for width >= 160 {
		dst := image.NewRGBA(image.Rect(0, 0, width, max(1, width*size.Height/size.Width)))
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
		var out bytes.Buffer
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 72}); err != nil {
			return "", err
		}
		if out.Len() <= 480<<10 {
			return base64.StdEncoding.EncodeToString(out.Bytes()), nil
		}
		width /= 2
	}
	return "", errScreen
}
