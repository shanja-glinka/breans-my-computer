package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
)

// docPlace is where a doc command may read and write: the work folder with the access of the role, and the area of the
// turn of the calling agent. Both paths have their links resolved and are pinned as opened directories (os.Root) for the whole
// command: every file is opened below one of them, one directory at a time, so a directory swapped for a link between the
// checks and the opening can neither lead out of it nor to another file than the one checked. turnShown is the area in the
// form the computer gave it, the form under which the agent sees the attached files and attaches a file to its result, so a
// new file in the area is named so.
type docPlace struct {
	folder     string
	mode       string
	turn       string
	turnShown  string
	folderRoot *os.Root
	turnRoot   *os.Root
	// closed refuses more paths than [checkNames], by the parts of the path without links; nil refuses none.
	closed func(parts []string) bool
}

func (p docPlace) canRead() bool {
	return p.folderRoot != nil && (p.mode == "read" || p.mode == "write")
}
func (p docPlace) canWrite() bool { return p.folderRoot != nil && p.mode == "write" }

// close releases the pinned directories.
func (p docPlace) close() {
	for _, r := range []*os.Root{p.folderRoot, p.turnRoot} {
		if r != nil {
			_ = r.Close()
		}
	}
}

// docBeforeOpen is called with the resolved path of a file after its checks and before it is opened or created; the tests
// change the directories there, as another process could.
var docBeforeOpen = func(string) {} //nolint:gochecknoglobals // a hook of the tests, never set by the program

// docPlaceFrom reads the place from the environment the computer gives a tool of a role. Without it (a person runs the
// command in a terminal) the working directory is the work folder with write access, and manual is true.
func docPlaceFrom(env docEnv) (place docPlace, manual bool, err error) {
	mode, ok := env.lookup(roletoolexec.EnvFolderMode)
	if !ok {
		wd, err := env.getwd()
		if err != nil {
			return docPlace{}, true, refused("текущий каталог недоступен: %s", errText(err))
		}
		resolved, err := filepath.EvalSymlinks(wd)
		if err != nil {
			return docPlace{}, true, refused("текущий каталог недоступен: %s", errText(err))
		}
		root, err := os.OpenRoot(resolved)
		if err != nil {
			return docPlace{}, true, refused("текущий каталог недоступен: %s", errText(err))
		}
		return docPlace{folder: resolved, mode: "write", folderRoot: root}, true, nil
	}
	switch mode {
	case "none", "read", "write":
	default:
		return docPlace{}, false, refused("компьютер передал непонятный режим папки работы %q", mode)
	}
	place.mode = mode
	if folder, _ := env.lookup(roletoolexec.EnvWorkFolder); folder != "" && mode != "none" {
		if !filepath.IsAbs(folder) {
			return docPlace{}, false, refused("компьютер передал папку работы не полным путём")
		}
		resolved, err := filepath.EvalSymlinks(folder)
		if err != nil {
			return docPlace{}, false, refused("папка работы недоступна: %s", errText(err))
		}
		root, err := os.OpenRoot(resolved)
		if err != nil {
			return docPlace{}, false, refused("папка работы недоступна: %s", errText(err))
		}
		place.folder, place.folderRoot = resolved, root
	}
	if place.folderRoot == nil {
		place.mode = "none"
	}
	if turn, _ := env.lookup(roletoolexec.EnvTurnDir); turn != "" && filepath.IsAbs(turn) {
		if resolved, err := filepath.EvalSymlinks(turn); err == nil {
			if root, err := os.OpenRoot(resolved); err == nil {
				place.turn, place.turnShown, place.turnRoot = resolved, filepath.Clean(turn), root
			}
		}
	}
	return place, false, nil
}

// within reports whether path is root or lies under it; both are clean absolute paths.
func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// checkNames refuses a path whose components the filter of the attachments takes for secrets (.env, *.key, credentials…, .git), and
// applies the policy of the protected paths of a work (orchestration, the owner of the profile of a turn): the directories of the
// notes of works (.breans, .git/breans) are neither read nor written at any depth, and a path a turn may read and not write (the
// configuration of the CLIs, the editor and the shell environment) is not written. write says the path is of a new file.
func checkNames(root, path string, write bool) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return refused("путь недоступен")
	}
	var parts []string
	for c := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if c != "" && c != "." {
			parts = append(parts, c)
		}
	}
	if len(parts) == 0 {
		return refused("путь называет каталог, а не файл")
	}
	if err := (hostfiles.Filter{}).Check(parts); err != nil {
		return refused("файл с таким именем не читается и не создаётся: имя похоже на секрет (%s)", nameText(filepath.Base(path)))
	}
	for _, name := range orch.WorkspaceNoteDirNames() {
		if holdsComponents(parts, name, false) {
			return refused("служебные заметки Работы (%s) командами не читаются и не создаются", name)
		}
	}
	if write {
		for _, name := range noWriteNames() {
			if holdsComponents(parts, name, false) {
				return refused("в %s файлы не создаются: это настройки программ владельца", name)
			}
		}
		for _, name := range orch.WorkspaceProtectedNames() {
			if holdsComponents(parts, name, true) {
				return refused("в %s файлы не создаются: это защищённое место папки работы", name)
			}
		}
	}
	return nil
}

// noWriteNames are the names of [orch.WorkspaceNoWriteGlobs] without their "**/" and "/**": a path that holds one of them at any
// depth is not written.
func noWriteNames() []string {
	var names []string
	for _, glob := range orch.WorkspaceNoWriteGlobs() {
		name := strings.TrimSuffix(strings.TrimPrefix(glob, "**/"), "/**")
		if name != "" && !strings.Contains(name, "*") && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// holdsComponents reports whether the components of parts hold the components of name in a row, ignoring case as the file
// systems of macOS do: at the start only when anchored, at any depth otherwise.
func holdsComponents(parts []string, name string, anchored bool) bool {
	want := strings.Split(name, "/")
	for at := 0; at+len(want) <= len(parts); at++ {
		match := true
		for i, w := range want {
			if !strings.EqualFold(parts[at+i], w) {
				match = false
				break
			}
		}
		if match {
			return true
		}
		if anchored {
			return false
		}
	}
	return false
}

func lowerExt(p string) string { return strings.ToLower(filepath.Ext(p)) }

// errMoved is the refusal of a path whose directories changed between the checks and the opening.
func errMoved(arg string) error {
	return refused("путь %s изменился во время проверки: повтори вызов", nameText(arg))
}

// openDir opens the directory rel below root — a path without links, as the checks resolved it — one directory at a time:
// each step must be a directory that is not a link, and the directory opened must be the very one that was looked at. The
// returned directory is closed by the caller unless it is root itself.
func openDir(root *os.Root, rel, arg string) (*os.Root, error) {
	cur := root
	release := func() {
		if cur != root {
			_ = cur.Close()
		}
	}
	if rel == "." || rel == "" {
		return root, nil
	}
	for c := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		seen, err := cur.Lstat(c)
		if err != nil || !seen.IsDir() {
			release()
			return nil, errMoved(arg)
		}
		next, err := cur.OpenRoot(c)
		if err != nil {
			release()
			return nil, errMoved(arg)
		}
		got, err := next.Stat(".")
		if err != nil || !os.SameFile(seen, got) {
			_ = next.Close()
			release()
			return nil, errMoved(arg)
		}
		release()
		cur = next
	}
	return cur, nil
}

// links returns the number of hard links of an opened file, or 0 when the system does not tell it.
func links(st os.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Nlink) //nolint:unconvert // Nlink is uint16 on darwin and uint64 on linux
	}
	return 0
}

// readSource reads a file the command may read: its extension one of exts, its path inside the work folder (when the role
// may read it) or the area of the turn after its links are resolved, at most limit bytes. The file is opened below the pinned
// directory of its place and checked once opened: the very file checked, a regular file with one hard link (another link could
// name it outside the place or under a name the filter refuses), within limit. shown is how the output names it.
func readSource(place docPlace, arg string, exts []string, limit int64) (data []byte, shown string, err error) {
	f, shown, err := openSource(place, arg, exts, limit)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	data, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, "", broken("файл не прочитан: %s", errText(err))
	}
	if int64(len(data)) > limit {
		return nil, "", refused("файл больше допустимого: предел %d байт", limit)
	}
	return data, shown, nil
}

// openSource opens a file the command may read under the rules of [readSource] and returns it open; the caller closes it. The
// programs the video commands start read such a file through its descriptor, never by its path.
func openSource(place docPlace, arg string, exts []string, limit int64) (opened *os.File, shown string, err error) {
	if strings.TrimSpace(arg) == "" || strings.ContainsRune(arg, 0) {
		return nil, "", refused("путь к файлу пуст")
	}
	if !slices.Contains(exts, lowerExt(arg)) {
		return nil, "", refused("здесь читаются только файлы %s, а не %q", strings.Join(exts, ", "), filepath.Base(arg))
	}
	full := filepath.Clean(arg)
	if !filepath.IsAbs(arg) {
		switch {
		case place.canRead():
			full = filepath.Join(place.folder, arg)
		case place.folderRoot == nil && place.turnRoot != nil:
			// A role without the work folder names a file of the area of its turn from the root of the area (attachments/…).
			full = filepath.Join(place.turn, arg)
		default:
			return nil, "", refused("у роли нет доступа к папке работы: приложенный файл называй полным путём, который тебе показан")
		}
	}
	resolved, err := filepath.EvalSymlinks(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", refused("файл не найден: %s", nameText(arg))
	}
	if err != nil {
		return nil, "", refused("файл недоступен: %s", nameText(arg))
	}
	var (
		rootPath string
		root     *os.Root
	)
	switch {
	case place.canRead() && within(resolved, place.folder):
		rootPath, root = place.folder, place.folderRoot
	case place.turnRoot != nil && within(resolved, place.turn):
		rootPath, root = place.turn, place.turnRoot
	default:
		return nil, "", refused("путь %s ведёт за пределы папки работы и области хода", nameText(arg))
	}
	if err := checkNames(rootPath, resolved, false); err != nil {
		return nil, "", err
	}
	if !slices.Contains(exts, lowerExt(resolved)) {
		return nil, "", refused("путь %s ведёт к файлу другого вида", nameText(arg))
	}
	rel, err := filepath.Rel(rootPath, resolved)
	if err != nil || rel == "." {
		return nil, "", refused("путь называет каталог, а не файл")
	}
	if place.closed != nil && place.closed(strings.Split(filepath.ToSlash(rel), "/")) {
		return nil, "", refused("файл %s закрыт: в таком месте лежат ключи, пароли или данные браузера", nameText(arg))
	}
	docBeforeOpen(resolved)
	dir, err := openDir(root, filepath.Dir(rel), arg)
	if err != nil {
		return nil, "", err
	}
	if dir != root {
		defer func() { _ = dir.Close() }()
	}
	base := filepath.Base(rel)
	seen, err := dir.Lstat(base)
	if err != nil || !seen.Mode().IsRegular() {
		return nil, "", refused("это не обычный файл: %s", nameText(arg))
	}
	f, err := dir.OpenFile(base, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, "", refused("файл недоступен: %s", nameText(arg))
	}
	defer func() {
		if err != nil {
			_ = f.Close()
		}
	}()
	st, err := f.Stat()
	switch {
	case err != nil || !st.Mode().IsRegular():
		return nil, "", refused("это не обычный файл: %s", nameText(arg))
	case !os.SameFile(seen, st):
		return nil, "", errMoved(arg)
	case links(st) != 1:
		return nil, "", refused("у файла %s несколько жёстких ссылок: такой файл не читается — скопируй его", nameText(arg))
	case st.Size() > limit:
		return nil, "", refused("файл больше допустимого: %d байт, предел %d", st.Size(), limit)
	}
	return f, nameText(filepath.Base(resolved)), nil
}

// docTarget is where a new file is created: its directory, pinned, and its name there; arg is the path as the agent named it
// and shown is how the output names the new file.
type docTarget struct {
	dir   *os.Root
	own   bool
	base  string
	arg   string
	shown string
}

// close releases the directory of the target.
func (t *docTarget) close() {
	if t != nil && t.own && t.dir != nil {
		_ = t.dir.Close()
	}
}

// writeTarget checks where a new file may be created: the extension ext, a directory that exists, inside the work folder
// when the role may change files there or inside the area of the turn, after the links of the directory are resolved; no file
// of that name. The directory is opened below the pinned directory of its place and kept open until the file is created.
func writeTarget(place docPlace, arg, ext string) (*docTarget, error) {
	if strings.TrimSpace(arg) == "" || strings.ContainsRune(arg, 0) {
		return nil, refused("путь нового файла пуст")
	}
	if lowerExt(arg) != ext {
		return nil, refused("новый файл здесь — только %s, а не %q", ext, filepath.Base(arg))
	}
	full := filepath.Clean(arg)
	if !filepath.IsAbs(arg) {
		switch {
		case place.folderRoot == nil && place.turnRoot != nil:
			// A role without the work folder creates its files in the area of its turn: a relative path is from the root of the area.
			full = filepath.Join(place.turn, arg)
		case place.folderRoot == nil || place.mode == "none":
			return nil, refused("у роли нет доступа к папке работы: создай файл в области своего хода, назвав полный путь%s", turnHint(place))
		case place.mode != "write":
			return nil, refused("роль не меняет файлы папки работы: создай файл в области своего хода, назвав полный путь%s", turnHint(place))
		default:
			full = filepath.Join(place.folder, arg)
		}
	}
	base := filepath.Base(full)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return nil, refused("у нового файла нет имени")
	}
	dirPath, err := filepath.EvalSymlinks(filepath.Dir(full))
	if errors.Is(err, os.ErrNotExist) {
		return nil, refused("каталога %s нет: создай файл в существующем каталоге", nameText(filepath.Dir(arg)))
	}
	if err != nil {
		return nil, refused("каталог недоступен: %s", nameText(filepath.Dir(arg)))
	}
	var (
		rootPath string
		root     *os.Root
	)
	switch {
	case place.canWrite() && within(dirPath, place.folder):
		rootPath, root = place.folder, place.folderRoot
	case place.turnRoot != nil && within(dirPath, place.turn):
		rootPath, root = place.turn, place.turnRoot
	case place.folder != "" && within(dirPath, place.folder):
		return nil, refused("роль не меняет файлы папки работы: создай файл в области своего хода%s", turnHint(place))
	default:
		return nil, refused("путь %s ведёт за пределы папки работы и области хода", nameText(arg))
	}
	target := filepath.Join(dirPath, base)
	if err := checkNames(rootPath, target, true); err != nil {
		return nil, err
	}
	relDir, err := filepath.Rel(rootPath, dirPath)
	if err != nil {
		return nil, refused("каталог недоступен: %s", nameText(filepath.Dir(arg)))
	}
	docBeforeOpen(target)
	dir, err := openDir(root, relDir, arg)
	if err != nil {
		return nil, err
	}
	t := &docTarget{dir: dir, own: dir != root, base: base, arg: arg}
	if _, err := dir.Lstat(base); err == nil {
		t.close()
		return nil, refused("файл %s уже есть: существующий файл не перезаписывается, выбери новое имя", nameText(arg))
	}
	t.shown = target
	switch rootPath {
	case place.folder:
		if rel, err := filepath.Rel(place.folder, target); err == nil {
			t.shown = rel + " (в папке работы)"
		}
	case place.turn:
		// The full path in the form the computer gave the area: the agent attaches the file to its result by this path.
		if rel, err := filepath.Rel(place.turn, target); err == nil {
			t.shown = filepath.Join(place.turnShown, rel)
		}
	}
	t.shown = nameText(t.shown)
	return t, nil
}

func turnHint(place docPlace) string {
	if place.turnRoot == nil {
		return " (область хода этому вызову компьютер не передал)"
	}
	return " (" + nameText(place.turnShown) + ")"
}

// createNew writes data to the new file of t: in its pinned directory, never over an existing file and never through a link.
func createNew(t *docTarget, data []byte) error {
	f, err := t.dir.OpenFile(t.base, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if errors.Is(err, os.ErrExist) {
		return refused("файл %s уже есть: существующий файл не перезаписывается, выбери новое имя", nameText(t.arg))
	}
	if err != nil {
		return broken("файл %s не создан: %s", nameText(t.arg), errText(err))
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = t.dir.Remove(t.base) // the file this command just created and could not finish
		return broken("файл %s не записан: %s", nameText(t.arg), errText(err))
	}
	if err := f.Close(); err != nil {
		_ = t.dir.Remove(t.base)
		return broken("файл %s не записан: %s", nameText(t.arg), errText(err))
	}
	return nil
}

// errText is the reason of err without the path an error of the file system carries: a message never prints a path of the
// computer the agent did not name itself.
func errText(err error) string {
	var (
		pathErr *os.PathError
		linkErr *os.LinkError
		sysErr  *os.SyscallError
	)
	switch {
	case errors.Is(err, os.ErrPermission):
		return "нет прав"
	case errors.Is(err, os.ErrNotExist):
		return "нет такого файла или каталога"
	case errors.As(err, &pathErr):
		return pathErr.Err.Error()
	case errors.As(err, &linkErr):
		return linkErr.Err.Error()
	case errors.As(err, &sysErr):
		return sysErr.Err.Error()
	}
	return err.Error()
}

// cleanText drops from text the characters a terminal or a reader would act on: the control characters but the line break
// and the tab (ESC with them, so an escape sequence loses its effect), DEL, the C1 controls and the marks that turn the
// direction of text.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return -1
		case r == 0x061c || r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// nameText is a name of a file, a sheet or a path for one line of the output: cleanText with line breaks and tabs as spaces.
func nameText(s string) string {
	return cleanText(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		return r
	}, s))
}
