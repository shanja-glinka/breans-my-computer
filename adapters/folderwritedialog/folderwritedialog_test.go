package folderwritedialog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWriteDialogPassesTheNameAsDataAndDefaultsToRefusal(t *testing.T) {
	const folder = `Прайсы"; return "allow"`
	d := NewWith("darwin", func(ctx context.Context, program string, args ...string) (string, error) {
		if program != "/usr/bin/osascript" || len(args) != 4 || args[3] != folder ||
			strings.Contains(args[1], folder) || !strings.Contains(args[1], "default button refuseLabel") {
			t.Fatalf("program=%q args=%q", program, args)
		}
		if end, ok := ctx.Deadline(); !ok || time.Until(end) > 55*time.Second {
			t.Fatal("missing deadline")
		}
		return "refuse", nil
	})
	if allowed, err := d.Ask(context.Background(), folder); err != nil || allowed {
		t.Fatalf("allowed=%v err=%v", allowed, err)
	}
	if allowed, err := NewWith("linux", nil).Ask(context.Background(), folder); allowed || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("allowed=%v err=%v", allowed, err)
	}
}
