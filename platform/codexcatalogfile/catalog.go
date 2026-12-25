package codexcatalogfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxBytes = 4 << 20

// modelInfo checks the mandatory fields of the pinned ModelsResponse. Optional
// and unknown metadata remain byte-preserved; Codex validates its full schema.
type modelInfo struct {
	Slug                     string             `json:"slug"`
	DisplayName              *string            `json:"display_name"`
	SupportedReasoningLevels *[]json.RawMessage `json:"supported_reasoning_levels"`
	ShellType                *string            `json:"shell_type"`
	Visibility               *string            `json:"visibility"`
	SupportedInAPI           *bool              `json:"supported_in_api"`
	Priority                 *int32             `json:"priority"`
	SupportVerbosity         *bool              `json:"support_verbosity"`
	TruncationPolicy         *struct {
		Mode  *string `json:"mode"`
		Limit *int64  `json:"limit"`
	} `json:"truncation_policy"`
	ExperimentalSupportedTools *[]string `json:"experimental_supported_tools"`
	UseResponsesLite           *bool     `json:"use_responses_lite"`
}

// Copy validates an absolute, current-user-owned 0600 regular source file and
// creates directory exclusively at 0700 with an exact 0600 catalog.json copy.
// A nonempty ModelsResponse must contain the exact requested model once. The
// supplied directory must be absent under a caller-owned launch home; collisions
// never overwrite or remove existing payloads. Callers remove the file and then
// its empty directory on refusal/completion. No process or model is invoked.
func Copy(source, directory, model string) (string, error) {
	if !validPath(source) || !validPath(directory) || strings.TrimSpace(model) == "" {
		return "", errors.New("invalid Codex model catalog path or requested model")
	}
	data, err := read(source)
	if err != nil {
		return "", err
	}
	if err := validate(data, model); err != nil {
		return "", err
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(directory, 0o700); err != nil { //nolint:gosec // G302 treats directories as files; owned private directory needs owner traversal
		return "", errors.Join(err, os.Remove(directory))
	}
	file := filepath.Join(directory, "catalog.json")
	if err := write(file, data); err != nil {
		return "", errors.Join(err, os.Remove(directory))
	}
	return file, nil
}

// Setting contains only a private absolute path for Codex's supported catalog
// override; catalog bytes and model instructions never become command arguments.
func Setting(path string) string { return fmt.Sprintf("model_catalog_json=%q", path) }

func validPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && strings.IndexFunc(path, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

func read(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // explicit trusted owner/mode/type checks on held descriptor
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil || !safe(before) {
		return nil, errors.New("codex model catalog must be an owned private bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !stable(before, after) || int64(len(data)) != before.Size() {
		return nil, errors.New("codex model catalog changed while reading")
	}
	current, err := os.Lstat(path)
	if err != nil || !stable(before, current) {
		return nil, errors.New("codex model catalog source identity changed")
	}
	return data, nil
}

func safe(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || info.Size() < 1 || info.Size() > maxBytes {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1 //nolint:gosec // Unix effective UID is nonnegative and fits uid_t
}

func stable(before, after os.FileInfo) bool {
	return safe(after) && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime()) && before.Mode() == after.Mode()
}

func validate(data []byte, model string) error {
	var catalog struct {
		Models []modelInfo `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil || len(catalog.Models) == 0 {
		return errors.New("codex model catalog requires a nonempty ModelsResponse")
	}
	seen := make(map[string]bool, len(catalog.Models))
	for _, entry := range catalog.Models {
		if strings.TrimSpace(entry.Slug) == "" || seen[entry.Slug] || !complete(entry) {
			return errors.New("codex model catalog contains invalid or duplicate model slugs")
		}
		seen[entry.Slug] = true
	}
	if !seen[model] {
		return errors.New("requested model absent from Codex model catalog")
	}
	return nil
}

func complete(entry modelInfo) bool {
	return entry.DisplayName != nil && entry.SupportedReasoningLevels != nil && entry.ShellType != nil && entry.Visibility != nil && entry.SupportedInAPI != nil && entry.Priority != nil && entry.SupportVerbosity != nil && entry.TruncationPolicy != nil && entry.TruncationPolicy.Mode != nil && entry.TruncationPolicy.Limit != nil && entry.ExperimentalSupportedTools != nil
}

func write(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // exclusive entry inside newly owned private directory
	if err != nil {
		return err
	}
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(data)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
