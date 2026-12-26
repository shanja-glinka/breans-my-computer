package projectkit

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/pagefiles"
)

// lookHTML serves a plain page without preparing dependencies or starting any code from the project.
func (k *Kit) lookHTML(ctx context.Context, r projectjobs.Request, files projectjobs.Files, out *projectjobs.Outcome) {
	if r.Page == nil || k.Look == nil {
		out.Reason, out.Detail = projectjobs.ReasonPage, "нечего открыть"
		return
	}
	dir := path.Clean(strings.TrimSpace(r.Dir))
	root, err := pageRoot(r.Folder, dir)
	if err != nil {
		out.Reason, out.Detail = projectjobs.ReasonPage, "папка страницы недоступна"
		return
	}
	defer func() { _ = root.Close() }()
	view, err := viewOf(r.Folder, dir)
	if err != nil || len(k.called(view)) > 0 {
		out.Reason, out.Detail = projectjobs.ReasonUnknown, "назови команду запуска страницы в script, например dev"
		return
	}
	before := k.Tree(ctx, r.Folder)
	seen, err := k.openHTML(ctx, root, r.Page, files)
	if err != nil {
		out.Reason, out.Detail = projectjobs.ReasonPage, err.Error()
		return
	}
	out.Page = &seen
	if before != "" && before == k.Tree(ctx, r.Folder) {
		out.Tree = before
	}
}

// Cover opens the root page for a result without invoking a project command or an installation.
func (k *Kit) Cover(ctx context.Context, folder, file string) error {
	root, err := pageRoot(folder, ".")
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	_, err = k.openHTML(ctx, root, &projectjobs.Page{Width: 390}, projectjobs.Files{Cover: file})
	return err
}

// pageRoot pins the real folder of the page and refuses links at every level.
func pageRoot(folder, dir string) (*os.Root, error) {
	before, err := os.Lstat(folder)
	if err != nil || !before.IsDir() || !fs.ValidPath(dir) {
		return nil, fs.ErrInvalid
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	if info, err := root.Stat("."); err != nil || !os.SameFile(info, before) {
		_ = root.Close()
		return nil, fs.ErrInvalid
	}
	if dir != "." {
		for part := range strings.SplitSeq(dir, "/") {
			if !pagePart(part) {
				_ = root.Close()
				return nil, fs.ErrPermission
			}
			sub, err := pagefiles.Subdir(root, part)
			_ = root.Close()
			if err != nil {
				return nil, err
			}
			root = sub
		}
	}
	return root, nil
}

// pagePart keeps private folders, settings and credentials out of every request, including assets.
func pagePart(name string) bool {
	return !strings.HasPrefix(name, ".") && !strings.HasPrefix(strings.ToLower(name), "credentials") && !secretName(name)
}

// openHTML resolves the requested page under the one-use prefix of the local server.
func (k *Kit) openHTML(ctx context.Context, root *os.Root, page *projectjobs.Page, files projectjobs.Files) (projectjobs.PageSeen, error) {
	if k.Look == nil {
		return projectjobs.PageSeen{}, errors.New("браузер недоступен")
	}
	ref, err := url.Parse(page.Path)
	if err != nil || ref.IsAbs() || ref.Host != "" || page.Path != "" && !strings.HasPrefix(page.Path, "/") {
		return projectjobs.PageSeen{}, errors.New("путь страницы начинается с / и не содержит адреса сервера")
	}
	name := strings.TrimPrefix(ref.Path, "/")
	if name == "" || strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	ext := strings.ToLower(path.Ext(name))
	if ext != ".html" && ext != ".htm" {
		return projectjobs.PageSeen{}, errors.New("без команды укажи путь к HTML-странице, например /index.html")
	}
	address, closePage, err := pagefiles.Serve(ctx, root, name, pagePart)
	if err != nil {
		return projectjobs.PageSeen{}, errors.New("не удалось открыть HTML-страницу в папке проекта")
	}
	defer closePage()
	u, err := url.Parse(address)
	if err != nil {
		return projectjobs.PageSeen{}, err
	}
	u.RawQuery, u.Fragment = ref.RawQuery, ref.Fragment
	return k.visit(ctx, u.String(), page, files)
}
