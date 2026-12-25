package desktoptool

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

func TestComputerScreenJPEG(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1800, 900))); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"data": map[string]any{"data": b.Bytes()}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := screenJPEG(raw)
	if err != nil {
		t.Fatal(err)
	}
	pic, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	size, err := jpeg.DecodeConfig(bytes.NewReader(pic))
	if err != nil || size.Width != 1440 || size.Height != 720 {
		t.Fatalf("size %v: %v", size, err)
	}
	if _, err := screenJPEG([]byte("{}")); err == nil {
		t.Fatal("empty capture")
	}
}

func TestScreenInputAndLink(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"data":[{"bounds":{"width":1512,"height":982}}]}`)
	got, err := screenPointer(raw, "click", "10000,10000")
	if err != nil || !slices.Contains(got, "--xy=1511,981") {
		t.Fatal(got, err)
	}
	for _, s := range []string{"-1,0", "0,10001", "0,0;open", ""} {
		if _, err := screenPointer(raw, "click", s); err == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"https://user@a.b.ts.net:7443", "http://x.ts.net:7443", "https://x.ts.net:7443/?token=x", "https://x.ts.net:7443/t/key", "https://x.ts.net.example:7443"} {
		if _, err := viewerURL(s); err == nil {
			t.Fatal(s)
		}
	}
	if got, err := viewerURL("https://mac.net.ts.net:7443/"); err != nil || got != "https://mac.net.ts.net:7443" {
		t.Fatal(got, err)
	}
}

func TestLinuxScreenError(t *testing.T) {
	for _, raw := range []string{"libc.so.6: version GLIBC_2.35 not found", "error while loading shared libraries: libXtst.so.6"} {
		if !errors.Is(linuxScreenError(errScreen, []byte(raw)), clisupport.ErrDesktopRuntime) || linuxScreenError(nil, []byte(raw)) != nil {
			t.Fatal(raw)
		}
	}
	if !errors.Is(linuxScreenError(errScreen, []byte("display not found")), errScreen) {
		t.Fatal("misdiagnosed display")
	}
}

func TestLoaderDiagnosticDrainsLongOutput(t *testing.T) {
	var d loaderDiagnostic
	src := struct{ io.Reader }{bytes.NewReader(bytes.Repeat([]byte("x"), 65536))}
	if n, err := io.Copy(&d, src); err != nil || n != 65536 || len(d) != 4096 {
		t.Fatalf("read %d, retained %d: %v", n, len(d), err)
	}
}
