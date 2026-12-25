package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

// TestDataFlagMustBeTheDataDirectory checks that with WORKCORE_DATA_DIR set, the core uses that directory, accepts
// a --data flag only when it names the same directory, and refuses any other one with a message that names the
// variable.
func TestDataFlagMustBeTheDataDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WORKCORE_DATA_DIR", dir)

	for _, data := range []string{"", dir} {
		cfg, err := loadConfig(data)
		if err != nil || cfg.DataDir != dir {
			t.Fatalf("loadConfig(%q): dir %q, err %v; want %q", data, cfg.DataDir, err, dir)
		}
	}
	other := filepath.Join(t.TempDir(), "other")
	_, err := loadConfig(other)
	if err == nil {
		t.Fatalf("--data %q was accepted next to WORKCORE_DATA_DIR %q", other, dir)
	}
	if !strings.Contains(err.Error(), "WORKCORE_DATA_DIR") {
		t.Fatalf("refusal does not tell to set WORKCORE_DATA_DIR: %v", err)
	}
}

// TestDataFlagWithoutVariableMustBeTheDefault checks that without WORKCORE_DATA_DIR the core uses the default
// directory that the host worker denies, and that --data may name only that default.
func TestDataFlagWithoutVariableMustBeTheDefault(t *testing.T) {
	t.Setenv("WORKCORE_DATA_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	def, err := config.DefaultWorkCoreDataDir()
	if err != nil {
		t.Fatalf("default data directory: %v", err)
	}
	if want := filepath.Join(home, ".breans", "workcore"); def != want {
		t.Fatalf("default data directory %q, want %q", def, want)
	}

	for _, data := range []string{"", def} {
		cfg, err := loadConfig(data)
		if err != nil || cfg.DataDir != def {
			t.Fatalf("loadConfig(%q): dir %q, err %v; want the default %q", data, cfg.DataDir, err, def)
		}
	}
	if _, err := loadConfig(filepath.Join(home, "elsewhere")); err == nil || !strings.Contains(err.Error(), "WORKCORE_DATA_DIR") {
		t.Fatalf("a --data outside the default was not refused with the variable named: %v", err)
	}
}

// TestServeRefusesMismatchedDataFlagAtStartup checks that serve stops with a usage exit and the refusal before it
// opens any data directory, so a mismatched --data never creates or locks a second store.
func TestServeRefusesMismatchedDataFlagAtStartup(t *testing.T) {
	t.Setenv("WORKCORE_DATA_DIR", t.TempDir())
	var stderr bytes.Buffer
	if code := serve(context.Background(), []string{"--data", t.TempDir()}, &stderr); code != exitUsage {
		t.Fatalf("serve exit %d, want the usage exit %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "WORKCORE_DATA_DIR") {
		t.Fatalf("serve did not explain the refusal: %q", stderr.String())
	}
}
