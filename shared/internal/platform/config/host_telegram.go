package config

import (
	"errors"
	"strconv"
)

// ValidateTelegram checks the Telegram application key of this build: the id and the hash come together, the id is positive and the
// hash has the 32 hexadecimal characters Telegram issues. Both values empty means the build has no Telegram. An error never carries
// the hash.
func (c HostWorkerConfig) ValidateTelegram() error {
	if c.TelegramAPIID == 0 && c.TelegramAPIHash == "" {
		return nil
	}
	if c.TelegramAPIID <= 0 || !validTelegramHash(c.TelegramAPIHash) {
		return errors.New("OPS_TELEGRAM_APP_API_ID and OPS_TELEGRAM_APP_API_HASH must be set together: a positive id and a 32-character hash")
	}
	return nil
}

// validTelegramHash reports whether hash has the 32 hexadecimal characters of a Telegram application hash.
func validTelegramHash(hash string) bool {
	if len(hash) != 32 {
		return false
	}
	for i := range len(hash) {
		c := hash[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// LoadHostWorkerWithBuildKey is [LoadHostWorker] with the Telegram application key of this build as the fallback. buildID and buildHash are
// the link-time values of the hostworker binary; they fill the key only when the environment sets neither OPS_TELEGRAM_APP_API_ID nor
// OPS_TELEGRAM_APP_API_HASH, so an explicit environment always wins. Empty build values leave Telegram unconfigured.
func LoadHostWorkerWithBuildKey(buildID, buildHash string) (HostWorkerConfig, error) {
	cfg, err := LoadHostWorker()
	if err != nil {
		return HostWorkerConfig{}, err
	}
	if cfg.TelegramAPIID != 0 || cfg.TelegramAPIHash != "" || (buildID == "" && buildHash == "") {
		return cfg, nil
	}
	if buildID != "" {
		id, err := strconv.Atoi(buildID)
		if err != nil {
			return HostWorkerConfig{}, errors.New("the Telegram application id of this build is not a number")
		}
		cfg.TelegramAPIID = id
	}
	cfg.TelegramAPIHash = buildHash
	if err := cfg.ValidateTelegram(); err != nil {
		return HostWorkerConfig{}, err
	}
	return cfg, nil
}
