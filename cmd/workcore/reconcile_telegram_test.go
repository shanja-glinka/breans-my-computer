package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestSettleTelegramGrantsGoesOnPastAFailedWork(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var swept []string
	sweep := func(_ context.Context, id string) error {
		swept = append(swept, id)
		if id == "broken" {
			return errors.New("store down")
		}
		return nil
	}
	settleTelegramGrants(t.Context(), []string{"broken", "fine"}, sweep, logger)
	if got := strings.Join(swept, ","); got != "broken,fine" {
		t.Fatalf("swept %q, want the failed work and then the next one", got)
	}
	if out := logs.String(); !strings.Contains(out, "store down") || !strings.Contains(out, "work=broken") {
		t.Fatalf("the failure was not logged: %s", out)
	}
}

func TestSettleTelegramGrantsEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var swept []string
	sweep := func(_ context.Context, id string) error {
		swept = append(swept, id)
		return nil
	}
	settleTelegramGrants(ctx, []string{"a", "b"}, sweep, slog.New(slog.DiscardHandler))
	if len(swept) != 0 {
		t.Fatalf("a cancelled reconciliation swept %v", swept)
	}
}
