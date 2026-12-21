package codexpromptfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Write creates one exclusive private instruction file; collisions are refused.
// Its parent is an owned private attempt/session directory supplied by the caller.
func Write(path, text string) error {
	if !filepath.IsAbs(path) || text == "" || len(text) > 1<<20 || !utf8.ValidString(text) || strings.IndexFunc(path, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return errors.New("invalid Codex application instruction file")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // owned private parent; exclusive final entry
	if err != nil {
		return err
	}
	if err = f.Chmod(0o600); err == nil {
		_, err = f.WriteString(text)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

// Setting contains only the private absolute path, not application text.
func Setting(path string) string { return fmt.Sprintf("model_instructions_file=%q", path) }
