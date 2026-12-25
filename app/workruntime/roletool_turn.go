package workruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// toolTurnArea is the area of the turn the host sent with a call of work_tool (D-179 item 3), or "" when the work core does not
// accept it; a refused area only leaves the run without one, the call goes on.
//
// The work core does not know the sessions of the host, so it cannot prove that the path is the session folder of this very
// attempt. It checks what it knows itself: the path is absolute, clean, bounded and valid text; it names a directory that exists
// and is not itself a link; the directory belongs to the user of this program and is closed to everyone else (no access of the
// group or of others: the host makes the session folder 0700 by MkdirAll in workcaps.go, a shared directory such as /tmp is
// refused). The places it must not be are compared by identity, the device and the inode of the directories (os.SameFile), never
// by the text of the paths, so another spelling of the same directory (a case-insensitive file system, a link) is the same
// directory: it is not the root, not the home directory of the owner nor a directory that contains it, not the work folder, not
// a directory that contains it and not a directory inside it (a role that may not change the folder would write into it through
// the area). The path is returned in the form the host wrote, the form under which the host shows the attached files to the agent
// and takes the files the agent attaches to its result; the program of the tool opens it again as a pinned directory. The limit:
// another private directory of the owner that passes these checks is accepted; the socket that carries the value is private to
// the owner.
func toolTurnArea(ctx context.Context, folders folderReader, workID, home, given string) string {
	if given == "" || len(given) > workskillv1.MaxToolTurnDirBytes || !utf8.ValidString(given) || strings.ContainsRune(given, 0) ||
		!filepath.IsAbs(given) || filepath.Clean(given) != given {
		return ""
	}
	info, err := os.Lstat(given)
	if err != nil || !info.IsDir() || !privateToThisUser(info) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(given)
	if err != nil {
		return ""
	}
	area, err := os.Stat(resolved)
	if err != nil || !os.SameFile(area, info) {
		return ""
	}
	if top, err := os.Stat(string(filepath.Separator)); err != nil || os.SameFile(area, top) {
		return ""
	}
	if home != "" && holds(area, resolvedPath(home)) {
		return ""
	}
	if folders != nil {
		path, _, found, err := folders.Folder(ctx, workID)
		if err != nil {
			return ""
		}
		if found && path != "" {
			folder := resolvedPath(path)
			if holds(area, folder) || pathWithin(folder, resolved) {
				return ""
			}
			if seen, err := os.Stat(folder); err == nil && holds(seen, resolved) {
				return ""
			}
		}
	}
	return given
}

// privateToThisUser reports a directory that belongs to the user of this program and gives no access to its group or to others.
func privateToThisUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(st.Uid) == int64(os.Geteuid()) && info.Mode().Perm()&0o077 == 0
}

// holds reports whether dir is p or one of the directories above it, compared by identity: each directory on the way from p up
// to the root is looked at and compared with dir by os.SameFile. A directory of the way that cannot be looked at is compared by
// nothing, so the walk goes on above it.
func holds(dir os.FileInfo, p string) bool {
	if p == "" {
		return false
	}
	for cur := filepath.Clean(p); ; cur = filepath.Dir(cur) {
		if seen, err := os.Stat(cur); err == nil && os.SameFile(dir, seen) {
			return true
		}
		if up := filepath.Dir(cur); up == cur {
			return false
		}
	}
}

// resolvedPath is p with its links resolved, or p cleaned when it cannot be resolved (it does not exist now); "" stays "".
func resolvedPath(p string) string {
	if p == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// pathWithin reports whether p is dir or lies under it; both are clean absolute paths.
func pathWithin(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
