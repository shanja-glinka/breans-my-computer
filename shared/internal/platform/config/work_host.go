package config

import (
	"errors"
	"os"
	"strings"
	"syscall"

	"github.com/caarlos0/env/v11"
)

// WorkImageHostConfig configures image generation on the owner's personal Work host.
type WorkImageHostConfig struct {
	// ImageGenerationAPIKey is a credential of this personal computer, distinct from the platform provider key.
	ImageGenerationAPIKey string `env:"HOST_WORK_IMAGE_GENERATION_API_KEY"`
}

// LoadWorkImageHost reads the personal provider key from the environment, or from the protected Work data directory.
func LoadWorkImageHost(dataDir string) (WorkImageHostConfig, error) {
	var cfg WorkImageHostConfig
	if err := env.Parse(&cfg); err != nil {
		return WorkImageHostConfig{}, errors.New("invalid personal Work host configuration")
	}
	if cfg.ImageGenerationAPIKey == "" && dataDir != "" {
		key, err := workImageKeyFile(dataDir)
		if err != nil {
			return WorkImageHostConfig{}, err
		}
		cfg.ImageGenerationAPIKey = key
	}
	cfg.ImageGenerationAPIKey = strings.TrimSpace(cfg.ImageGenerationAPIKey)
	if len(cfg.ImageGenerationAPIKey) > MaxWorkImageKeyBytes || strings.ContainsAny(cfg.ImageGenerationAPIKey, "\r\n\x00") {
		return WorkImageHostConfig{}, errors.New("invalid HOST_WORK_IMAGE_GENERATION_API_KEY")
	}
	return cfg, nil
}

func workImageKeyFile(dataDir string) (string, error) {
	root, err := os.OpenRoot(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("could not open the Work data directory for image generation")
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile("image-provider.key", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("could not open the private Work image provider credential")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("the Work image provider credential must be a private regular file")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 { //nolint:gosec // the effective uid is nonnegative
		return "", errors.New("the Work image provider credential must belong only to this user")
	}
	return readWorkImageKey(f)
}
