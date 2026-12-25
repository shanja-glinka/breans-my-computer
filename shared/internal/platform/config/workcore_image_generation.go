package config

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
)

// MaxWorkImageKeyBytes bounds the personal image provider credential and its pipe payload.
const MaxWorkImageKeyBytes = 4096

// LoadWorkCoreImageKey consumes the optional image API key from an inherited descriptor. The environment
// carries the descriptor number; the service keeps the credential in memory.
func LoadWorkCoreImageKey() (string, error) {
	raw := os.Getenv("WORKCORE_IMAGE_GENERATION_KEY_FD")
	if raw == "" {
		return "", nil
	}
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 {
		return "", errors.New("WORKCORE_IMAGE_GENERATION_KEY_FD must be a descriptor number of 3 or more")
	}
	f := os.NewFile(uintptr(fd), "Work image provider credential")
	if f == nil {
		return "", errors.New("work image provider credential descriptor is unavailable")
	}
	defer func() { _ = f.Close() }()
	return readWorkImageKey(f)
}

func readWorkImageKey(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxWorkImageKeyBytes+1))
	if err != nil || len(data) > MaxWorkImageKeyBytes {
		return "", errors.New("work image provider credential could not be read")
	}
	key := strings.TrimSpace(string(data))
	if key == "" || strings.ContainsAny(key, "\r\n\x00") {
		return "", errors.New("work image provider credential is invalid")
	}
	return key, nil
}
