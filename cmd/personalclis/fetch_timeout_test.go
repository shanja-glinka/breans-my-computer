package main

import (
	"context"
	"testing"
	"time"
)

// TestFetchTimeoutIsTheFlagOrTheDefault: the bound of one archive download is the -fetch-timeout value, and the 15-minute default
// without it or for a non-positive value.
func TestFetchTimeoutIsTheFlagOrTheDefault(t *testing.T) {
	if got := fetchTimeoutOf(context.Background()); got != defaultFetchTimeout {
		t.Fatalf("default %v", got)
	}
	if got := fetchTimeoutOf(withFetchTimeout(context.Background(), 90*time.Minute)); got != 90*time.Minute {
		t.Fatalf("flag %v", got)
	}
	if got := fetchTimeoutOf(withFetchTimeout(context.Background(), 0)); got != defaultFetchTimeout {
		t.Fatalf("zero %v", got)
	}
}
