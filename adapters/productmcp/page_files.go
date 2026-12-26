package productmcp

import (
	"errors"
	"os"
	"path"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// savePage creates a fresh file in the same real out directory the helper collector accepts.
func savePage(root *os.Root, name string, png []byte) bool {
	const folder = loopv1.HelperFilesFolder
	st, err := root.Lstat(folder)
	if err != nil || !st.IsDir() || len(png) == 0 || path.Base(name) != name {
		return false
	}
	out, err := root.OpenRoot(folder)
	if err != nil {
		return false
	}
	defer out.Close() //nolint:errcheck // directory handle
	if cur, err := out.Stat("."); err != nil || !os.SameFile(st, cur) {
		return false
	}
	f, err := out.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_, err = f.Write(png)
	if errors.Join(err, f.Close()) != nil {
		_ = out.Remove(name)
		return false
	}
	return true
}
