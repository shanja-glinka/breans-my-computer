package videoengine

import (
	"context"
	"fmt"
	"image"
	"os"
	"strings"
	"testing"
)

type mapFiles map[string][]byte

func (m mapFiles) Read(name string, _ int64) ([]byte, error) {
	b, ok := m[name]
	if !ok {
		return nil, fmt.Errorf("no file %s", name)
	}
	return b, nil
}

// TestEveryKitDraws evaluates every kit and draws its first, middle and last frames: a kit that does not draw would be the
// first thing an agent copies.
func TestEveryKitDraws(t *testing.T) {
	ctx := context.Background()
	st, err := NewStudio(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	for _, k := range Kits() {
		files, ok := KitFiles(k.Name)
		if !ok {
			t.Fatalf("kit %s has no files", k.Name)
		}
		for _, need := range []string{"scene.js", "README.md", "voice.json"} {
			if _, ok := files[need]; !ok {
				t.Errorf("kit %s has no %s", k.Name, need)
			}
		}
		job := Job{Name: "scene.js", Source: files["scene.js"], Files: mapFiles(files)}
		set, err := st.Inspect(ctx, job)
		if err != nil {
			t.Fatalf("kit %s: %v", k.Name, err)
		}
		at := []float64{0.5, set.Duration * 0.25, set.Duration * 0.5, set.Duration * 0.75, set.Duration - 0.5}
		imgs, _, err := st.Still(ctx, job, at)
		if err != nil {
			t.Fatalf("kit %s: %v", k.Name, err)
		}
		if dir := os.Getenv("VIDEO_KIT_SHEETS"); dir != "" {
			var list []image.Image
			for _, im := range imgs {
				list = append(list, im)
			}
			f, err := os.Create(dir + "/" + strings.ReplaceAll(k.Name, "/", "_") + ".png")
			if err == nil {
				_ = EncodePNG(f, Sheet(list, 5, 360))
				_ = f.Close()
			}
		}
	}
}
