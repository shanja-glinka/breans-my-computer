package workbridgev1

import (
	"encoding/base64"
	"time"
	"unicode/utf8"
)

// Kinds of the change of a file in a result; ResultFileLeftOut is a file of the copy that does not go with the result.
const (
	ResultFileAdded    = "added"
	ResultFileModified = "modified"
	ResultFileRemoved  = "removed"
	ResultFileLeftOut  = "left_out"
)

// MaxResultFiles bounds the files one answer lists; Total counts all of them.
const MaxResultFiles = 200

// ResultFile is one file of the result of a work: its path inside the project, what became of it, the lines added and removed and its unified diff.
// A binary file, a file that looks like a secret and a file that did not fit (Truncated, the diff is cut or absent) are named without a diff.
type ResultFile struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	Added     int    `json:"added,omitempty"`
	Removed   int    `json:"removed,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Secret    bool   `json:"secret,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Patch     string `json:"patch,omitempty"`
}

// ResultChanges is what the result of a work changes in the project (D-224 item 5).
type ResultChanges struct {
	Version string       `json:"version"`
	Files   []ResultFile `json:"files"`
	Total   int          `json:"total"`
}

func (c ResultChanges) valid() bool {
	if len(c.Files) > MaxResultFiles || c.Total < len(c.Files) || c.Version != "" && !(ResultArgs{Version: c.Version}).Valid() {
		return false
	}
	for _, f := range c.Files {
		if f.Path == "" || len(f.Path) > MaxFolderPathBytes || !utf8.ValidString(f.Path) || !utf8.ValidString(f.Patch) || f.Added < 0 || f.Removed < 0 ||
			f.Patch != "" && (f.Binary || f.Secret) {
			return false
		}
		switch f.Kind {
		case ResultFileAdded, ResultFileModified, ResultFileRemoved, ResultFileLeftOut:
		default:
			return false
		}
	}
	return true
}

// ResultShot is a reduced picture (JPEG, base64) of the page the last successful check of the team looked at, and when it was taken (RFC 3339).
type ResultShot struct {
	JPEG string `json:"jpeg"`
	At   string `json:"at"`
}

// MaxResultShotBytes bounds the picture before its encoding, so the whole answer stays within MaxFolderAnswerBytes.
const MaxResultShotBytes = 84 << 10

func (s ResultShot) valid() bool {
	raw, err := base64.StdEncoding.DecodeString(s.JPEG)
	if err != nil || len(raw) > MaxResultShotBytes || len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return false
	}
	_, err = time.Parse(time.RFC3339, s.At)
	return err == nil
}
