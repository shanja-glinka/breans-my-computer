package redact

import (
	"bytes"
	"strings"
	"testing"
)

func TestIndexProtectsDelayedReceiptsAndStreamBoundaries(t *testing.T) {
	var index Index
	index.Add(map[string]string{"SAMPLE": "12345678abc!"})
	index.Add(map[string]string{"SAMPLE": "other-sample"})
	if index.Contains([]byte("SAMPLE")) || index.Unsafe(strings.NewReader("12345678abc?")) {
		t.Fatal("unrelated files must still pass")
	}
	if !index.Contains([]byte("prefix 12345678abc%21")) || !index.Contains([]byte("other-sample")) {
		t.Fatal("a rotated value is visible")
	}
	if !index.Unsafe(strings.NewReader(strings.Repeat("x", 65536+index.longest-3) + "12345678abc!suffix")) {
		t.Fatal("split value streamed")
	}
}

func TestVariableLogBatch(t *testing.T) {
	var buf bytes.Buffer
	var x Index
	x.Add(map[string]string{"S": "sample-value"})
	lines := []byte("one\n{\"msg\":\"sample-value\"}\ntwo\n")
	w := LogWriter{Out: &buf, Index: &x}
	if n, err := w.Write(lines); err != nil || n != len(lines) || buf.String() != "one\ntwo\n" {
		t.Fatal("log batch lost a safe line or sent a value")
	}
}
