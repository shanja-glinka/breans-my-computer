package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/caarlos0/env/v11"
)

// InstrumentalBinary is an operator-pinned executable, never a browser request.
type InstrumentalBinary struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
}

// InstrumentalTool is immutable deployment argv receiving only accepted JSON stdin.
type InstrumentalTool struct {
	ID     string             `json:"id"`
	Argv   []string           `json:"argv"`
	Binary InstrumentalBinary `json:"binary"`
}

// InstrumentalHost is a networkless Linux tool registry scoped to existing executors.
// Empty HOST_INSTRUMENTAL_CONFIG disables the capability; no global tools switch exists.
type InstrumentalHost struct {
	SystemdRun    InstrumentalBinary `json:"systemdRun"`
	Bubblewrap    InstrumentalBinary `json:"bubblewrap"`
	ReadOnlyRoots []string           `json:"readOnlyRoots"`
	Tools         []InstrumentalTool `json:"tools"`
	Executors     []string           `json:"executors"`
}

// LoadInstrumentalHost uses the canonical env loader and a private finite registry.
func LoadInstrumentalHost() (InstrumentalHost, error) {
	var settings struct {
		File string `env:"HOST_INSTRUMENTAL_CONFIG"`
	}
	if err := env.Parse(&settings); err != nil {
		return InstrumentalHost{}, err
	}
	if settings.File == "" {
		return InstrumentalHost{}, nil
	}
	if !filepath.IsAbs(settings.File) {
		return InstrumentalHost{}, fmt.Errorf("HOST_INSTRUMENTAL_CONFIG must be absolute")
	}
	info, err := os.Lstat(settings.File)
	if err != nil {
		return InstrumentalHost{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 64<<10 {
		return InstrumentalHost{}, fmt.Errorf("HOST_INSTRUMENTAL_CONFIG must be a private regular file <=64KiB")
	}
	raw, err := os.ReadFile(settings.File)
	if err != nil {
		return InstrumentalHost{}, err
	}
	var cfg InstrumentalHost
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return InstrumentalHost{}, err
	}
	if len(cfg.Executors) == 0 || len(cfg.Executors) > 8 {
		return InstrumentalHost{}, fmt.Errorf("instrumental executor list required and bounded")
	}
	return cfg, nil
}

// Enabled reports whether a deployment explicitly supplied an instrumental registry.
func (c InstrumentalHost) Enabled() bool { return len(c.Executors) > 0 }
