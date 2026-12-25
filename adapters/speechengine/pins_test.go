package speechengine

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

func TestEveryTargetPinsTheSpeechPrograms(t *testing.T) {
	for _, target := range webpage.Targets() {
		archives, ok := Pins(target)
		if !ok {
			t.Fatalf("%s has no pins", target)
		}
		seen := map[string]bool{}
		for _, a := range archives {
			if !strings.HasPrefix(a.URL, "https://github.com/") || len(a.SHA256) != 64 || a.Size <= 0 {
				t.Errorf("%s: %s: bad pin", target, a.URL)
			}
			for _, m := range a.Members {
				if len(m.SHA256) != 64 || seen[m.To] {
					t.Errorf("%s: %s: bad member", target, m.To)
				}
				seen[m.To] = true
			}
		}
		for _, p := range []string{asrPath, vadPath, ruDir + "/encoder.int8.onnx", multiDir + "/encoder.int8.onnx"} {
			if !seen[p] {
				t.Errorf("%s: no %s", target, p)
			}
		}
	}
}
