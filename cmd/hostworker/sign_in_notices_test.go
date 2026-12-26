package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

func TestSignInNoticesRetryAndDeduplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen")
	batch := []personalv1.SignInNotice{{ID: "one", Device: "Desktop\nMac"}}
	count := 0
	notify := func(_ context.Context, text string) error {
		count++
		if strings.ContainsAny(text, "\n\r") {
			t.Fatal("device inserted control character")
		}
		if count == 1 {
			return errors.New("offline")
		}
		return nil
	}
	for range 3 {
		notifySignIns(t.Context(), path, batch, notify)
	}
	if count != 2 {
		t.Fatalf("expected retry and persisted deduplication, got %d calls", count)
	}
}
