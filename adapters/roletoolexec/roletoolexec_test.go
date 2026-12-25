package roletoolexec

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var declared = []Argument{{Name: "namespace", Required: true}, {Name: "pod", Required: true}, {Name: "lines"}}

var template = []string{"kubectl", "logs", "-n", "{namespace}", "pod/{pod}", "--tail={lines}"}

func TestArgvFillsWordsAndDropsAnAbsentOptionalOne(t *testing.T) {
	got, err := Argv(template, declared, map[string]string{"namespace": "prod", "pod": "api-1", "lines": "50"})
	if err != nil || !reflect.DeepEqual(got, []string{"kubectl", "logs", "-n", "prod", "pod/api-1", "--tail=50"}) {
		t.Fatalf("argv = %v, %v", got, err)
	}
	got, err = Argv(template, declared, map[string]string{"namespace": "prod", "pod": "api-1"})
	if err != nil || !reflect.DeepEqual(got, []string{"kubectl", "logs", "-n", "prod", "pod/api-1"}) {
		t.Fatalf("argv without lines = %v, %v", got, err)
	}
}

func TestAValueStaysOneWordAndIsNeverAnOption(t *testing.T) {
	// What a shell would split or run stays one argument of the program.
	got, err := Argv(template, declared, map[string]string{"namespace": "prod; rm -rf ~ && $(id) | x > y", "pod": "a b"})
	if err != nil || got[3] != "prod; rm -rf ~ && $(id) | x > y" || got[4] != "pod/a b" || len(got) != 5 {
		t.Fatalf("argv = %q, %v", got, err)
	}
	for name, values := range map[string]map[string]string{
		"an option":        {"namespace": "--kubeconfig=/tmp/x", "pod": "p"},
		"a line break":     {"namespace": "a\nb", "pod": "p"},
		"a NUL":            {"namespace": "a\x00b", "pod": "p"},
		"too long":         {"namespace": strings.Repeat("a", MaxValueBytes+1), "pod": "p"},
		"unknown argument": {"namespace": "n", "pod": "p", "extra": "x"},
		"missing required": {"namespace": "n"},
	} {
		if _, err := Argv(template, declared, values); !errors.Is(err, ErrArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A value inside a word may begin with '-': it cannot become an option of its own.
	if got, err := Argv(template, declared, map[string]string{"namespace": "n", "pod": "p", "lines": "-1"}); err != nil || got[5] != "--tail=-1" {
		t.Fatalf("argv = %v, %v", got, err)
	}
}

func TestATemplateThatCannotRunIsRefused(t *testing.T) {
	for name, tpl := range map[string][]string{
		"empty":                  nil,
		"placeholder as program": {"{namespace}", "x"},
		"unknown placeholder":    {"echo", "{nope}"},
		"unclosed placeholder":   {"echo", "{namespace"},
	} {
		if _, err := Argv(tpl, declared, map[string]string{"namespace": "n", "pod": "p"}); !errors.Is(err, ErrTemplate) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRunReturnsOutputAndExitCode(t *testing.T) {
	res, err := Run(context.Background(), t.TempDir(), []string{"/bin/sh", "-c", "echo out; echo err 1>&2; exit 3"}, 0)
	if err != nil || res.ExitCode != 3 || !strings.Contains(res.Output, "out") || !strings.Contains(res.Output, "err") || res.Truncated || res.TimedOut {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if _, err := Run(context.Background(), t.TempDir(), []string{"/nonexistent/program"}, 0); err == nil {
		t.Fatal("a program that does not exist started")
	}
}

func TestRunStopsAtTheLimitsOfTimeAndOutput(t *testing.T) {
	start := time.Now()
	res, err := Run(context.Background(), t.TempDir(), []string{"/bin/sh", "-c", "sleep 30 & sleep 30"}, 300*time.Millisecond)
	if err != nil || !res.TimedOut || res.ExitCode != -1 || time.Since(start) > 10*time.Second {
		t.Fatalf("result = %+v, %v after %s", res, err, time.Since(start))
	}
	res, err = Run(context.Background(), t.TempDir(), []string{"/bin/sh", "-c", "head -c 200000 /dev/zero | tr '\\0' 'a'"}, 0)
	if err != nil || !res.Truncated || len(res.Output) != MaxOutputBytes {
		t.Fatalf("output %d bytes, truncated %v, %v", len(res.Output), res.Truncated, err)
	}
}

func TestRunImageOutputBoundsStdoutSeparatelyFromLegacyTextOutput(t *testing.T) {
	imageResult, err := RunImageOutput(context.Background(), t.TempDir(), []string{"/bin/sh", "-c", "head -c 100000 /dev/zero | tr '\\0' a; printf diagnostic >&2"}, 0)
	if err != nil || imageResult.Truncated || len(imageResult.Stdout) != 100000 || imageResult.Output != "diagnostic" {
		t.Fatalf("image output = stdout %d bytes, stderr %q, truncated %v, error %v", len(imageResult.Stdout), imageResult.Output, imageResult.Truncated, err)
	}

	legacy, err := Run(context.Background(), t.TempDir(), []string{"/bin/sh", "-c", "head -c 100000 /dev/zero | tr '\\0' a"}, 0)
	if err != nil || !legacy.Truncated || len(legacy.Output) != MaxOutputBytes || legacy.Stdout != "" {
		t.Fatalf("legacy output = %d bytes, truncated %v, separate stdout %d bytes, error %v", len(legacy.Output), legacy.Truncated, len(legacy.Stdout), err)
	}

	tooMuch, err := RunImageOutput(context.Background(), t.TempDir(), []string{"/bin/sh", "-c", "head -c 9000000 /dev/zero | tr '\\0' a"}, 0)
	if err != nil || !tooMuch.Truncated || len(tooMuch.Stdout) != MaxImageOutputBytes {
		t.Fatalf("oversize image stdout = %d bytes, truncated %v, error %v", len(tooMuch.Stdout), tooMuch.Truncated, err)
	}
}
