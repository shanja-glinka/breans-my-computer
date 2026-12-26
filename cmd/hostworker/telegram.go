package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/keycipher"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/telegramclient"
)

// hostTelegram is the Telegram account of this computer with the upkeep of what it keeps on the disk.
type hostTelegram interface {
	ports.TelegramClient
	Prune(olderThan time.Duration) (int, error)
	Close() error
}

// buildTelegramAPIID is the Telegram application id of this build, set by release/build.sh with -ldflags from
// OPS_TELEGRAM_APP_API_ID. It reaches the configuration through config.LoadHostWorkerWithBuildKey and is never logged.
//
//nolint:gochecknoglobals // set at link time by release/build.sh (-X main.buildTelegramAPIID)
var buildTelegramAPIID string

// buildTelegramAPIHash is the Telegram application hash of this build, set by release/build.sh with -ldflags from
// OPS_TELEGRAM_APP_API_HASH. It is a build secret: it is never logged or printed.
//
//nolint:gochecknoglobals // set at link time by release/build.sh (-X main.buildTelegramAPIHash)
var buildTelegramAPIHash string

// telegramRetention is how long downloaded Telegram media stays on this computer before it is removed.
const telegramRetention = 14 * 24 * time.Hour

// telegramPruneEvery is how often the downloaded Telegram media is swept for files past the retention.
const telegramPruneEvery = time.Hour

// telegramCipher selects the device Telegram envelope for installed computers.
func telegramCipher(cfg config.HostWorkerConfig) (*keycipher.Cipher, error) {
	if cfg.VaultKeyID == config.DeviceVaultID {
		return personalkey.TelegramCipher(cfg.PersonalKeyRoot)
	}
	keys, err := cfg.VaultKeys()
	if err != nil {
		return nil, err
	}
	return keycipher.New(cfg.VaultKeyID, keys)
}

// newTelegramClient builds the Telegram client of this host, with its session under the state directory. It is configured only on a
// personal computer that carries the application key of this build and the personal keyring. Anywhere else, or when the keyring is not
// available, it is unconfigured and every call answers that Telegram is not configured; the worker still starts.
func newTelegramClient(cfg config.HostWorkerConfig, state string, logger *slog.Logger) (hostTelegram, error) {
	if stand := standTelegram(); stand != nil {
		return stand, nil
	}
	opts := telegramclient.Options{StateDir: state, Logger: logger}
	if cfg.PersonalKeyRoot != "" && cfg.TelegramAPIID != 0 {
		cipher, err := telegramCipher(cfg)
		if err != nil {
			logger.Warn("telegram is off: the personal keyring of this computer is not available", slog.Any("error", err))
		} else {
			opts.APIID, opts.APIHash, opts.Sealer = cfg.TelegramAPIID, cfg.TelegramAPIHash, keycipher.NewTelegramSealer(cipher)
		}
	}
	return telegramclient.New(opts)
}

// runTelegramPrune removes the downloaded Telegram media past its retention at once and then every hour, until ctx ends.
func runTelegramPrune(ctx context.Context, client hostTelegram, logger *slog.Logger) {
	ticker := time.NewTicker(telegramPruneEvery)
	defer ticker.Stop()
	for {
		removed, err := client.Prune(telegramRetention)
		if err != nil {
			logger.WarnContext(ctx, "telegram media sweep failed", slog.Any("error", err))
		} else if removed > 0 {
			logger.InfoContext(ctx, "telegram media past retention removed", slog.Int("files", removed))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
