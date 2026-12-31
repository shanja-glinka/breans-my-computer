package selfcheck_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/selfcheck"
)

func TestVerdict(t *testing.T) {
	t.Parallel()
	late, found := selfcheck.Unfinished(context.DeadlineExceeded), errors.New("a command ran without an approval")
	refused := fmt.Errorf("start: %w", selfcheck.Finding(errors.New("a hook is installed")))
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nothing":                             {nil, false},
		"nothing to mark":                     {selfcheck.Unfinished(nil), false},
		"a deadline":                          {late, false},
		"a deadline with a note":              {fmt.Errorf("model: %w", late), false},
		"two unfinished rounds":               {errors.Join(late, fmt.Errorf("second: %w", late)), false},
		"a finding":                           {found, true},
		"a finding with a note":               {fmt.Errorf("model: %w", found), true},
		"a finding and an unfinished cleanup": {errors.Join(late, found), true},
		"a refusal of the launcher":           {selfcheck.Unfinished(errors.Join(context.Canceled, refused)), true},
		"a plain error of the launcher":       {selfcheck.Unfinished(errors.Join(context.Canceled, found)), false},
	} {
		if got := selfcheck.Verdict(tc.err); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
	if !errors.Is(late, context.DeadlineExceeded) {
		t.Error("the cause of an unfinished check is lost")
	}
}
