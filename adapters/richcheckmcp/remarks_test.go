package richcheckmcp

import "testing"

// TestRemarksPassAPlainMessageAndNameAnUnclosedChart: a plain message passes; a chart fence the product cannot draw is named.
func TestRemarksPassAPlainMessageAndNameAnUnclosedChart(t *testing.T) {
	if got := Remarks("Привет! Всё готово."); got != nil {
		t.Fatalf("plain message got remarks %q", got)
	}
	if got := Remarks("~~~chart\n{\"mark\":\"bar\"\n~~~"); len(got) == 0 {
		t.Fatalf("broken chart passed")
	}
}
