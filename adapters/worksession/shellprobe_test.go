package worksession_test

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// TestParseShellProbeReadsOnlyTheVerdictLinesOfTheMarker checks that the echo of the typed script, another run's lines and noise are not
// verdicts: only a line that begins with the marker's prefix counts.
func TestParseShellProbeReadsOnlyTheVerdictLinesOfTheMarker(t *testing.T) {
	t.Parallel()
	screen := "bash-3.2$ r() { printf '@@%s.%s=%s' \"$N\"; }\r\n" +
		"bash-3.2$ t write_folder x\r\n@@abc.write_folder=denied\r\n" +
		"@@zzz.write_folder=allowed\r\n  @@abc.read_folder=allowed  \r\nnoise=1\r\n@@abc.mark=shell-1\r\n@@abc.=x\r\n"
	got := worksession.ParseShellProbe(screen, "abc")
	want := map[string]string{"write_folder": "denied", "read_folder": "allowed", "mark": "shell-1"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}
