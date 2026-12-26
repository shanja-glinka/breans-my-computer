package projectkit

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// runRoot is where the folders of the runs lie: a short path, for the sockets in them.
const runRoot = "/tmp"

func fenceProgram() string {
	for _, at := range []string{"/usr/bin/bwrap", "/usr/local/bin/bwrap", "/bin/bwrap"} {
		if st, err := os.Stat(at); err == nil && st.Mode().IsRegular() {
			return at
		}
	}
	return ""
}

// wrap gives the command a file system, a network and a list of processes of its own. A path that is not bound does not exist inside.
// The network inside holds nothing but the command: this computer reaches its ports through a socket (dial), an installation reaches the
// public addresses through the proxy of this computer, and a run with fonts the gate of the fonts (webgate.go) at the same place.
func (k *Kit) wrap(f fence, c command) (command, cage, error) {
	argv := []string{
		k.fence, "--unshare-all", "--die-with-parent", "--cap-drop", "ALL", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--ro-bind", "/usr", "/usr", "--ro-bind", "/etc", "/etc", "--ro-bind-try", "/opt", "/opt",
	}
	for _, dir := range []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"} {
		info, err := os.Lstat(dir)
		switch {
		case err != nil:
		case info.Mode()&os.ModeSymlink != 0:
			if to, err := os.Readlink(dir); err == nil {
				argv = append(argv, "--symlink", to, dir)
			}
		default:
			argv = append(argv, "--ro-bind", dir, dir)
		}
	}
	for _, p := range append(slices.Clone(f.reads), f.self) {
		argv = append(argv, "--ro-bind-try", p, p)
	}
	writes := []string{f.folder, filepath.Join(f.run, "home"), filepath.Join(f.run, "tmp")}
	if f.cache != "" {
		writes = append(writes, f.cache)
	}
	for _, p := range writes {
		argv = append(argv, "--bind", p, p)
	}
	// Only what is there can be covered: a cover over a missing name would leave that name in the copy.
	for _, p := range f.fixed {
		argv = append(argv, "--ro-bind-try", p, p)
	}
	for _, p := range f.hidden {
		info, err := os.Lstat(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return command{}, cage{}, errUnguarded
		case info.IsDir():
			argv = append(argv, "--tmpfs", p, "--remount-ro", p)
		case info.Mode()&os.ModeSymlink != 0:
			// The place it leads to is hidden by itself (secretsOf); outside the copy it leads to nothing here.
		default:
			argv = append(argv, "--ro-bind", os.DevNull, p)
		}
	}
	sockets, err := os.MkdirTemp(f.run, "io") // a probe asks twice in one folder
	if err != nil {
		return command{}, cage{}, errors.New("временная папка запуска не создалась")
	}
	in := filepath.Join(sockets, "in.sock")
	ports, err := listen(in)
	if err != nil {
		return command{}, cage{}, err
	}
	file, err := ports.File()
	_ = ports.Close() // the copy goes to the command
	if err != nil {
		return command{}, cage{}, errors.New("сокет запуска не открылся")
	}
	clean, closed := func() { _ = file.Close() }, (func() []string)(nil)
	if f.out && k.Proxy == nil {
		clean()
		return command{}, cage{}, errors.New("для установки нет выхода в сеть")
	}
	if f.out || f.fonts {
		out := filepath.Join(sockets, "out.sock")
		web, err := listen(out)
		if err != nil {
			clean()
			return command{}, cage{}, err
		}
		argv = append(argv, "--ro-bind", out, webSocket)
		var stop func()
		if f.out {
			stop = k.Proxy(web)
		} else {
			gate := k.openFonts(web)
			stop, closed = gate.close, gate.closed
			c.env = append(slices.Clone(c.env), fontsEnv(webAddress)...)
		}
		clean = func() { stop(); _ = file.Close() }
	}
	if f.out {
		// Node reads the variables of a proxy only when it is told to.
		for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "npm_config_proxy", "npm_config_https_proxy"} {
			c.env = append(c.env, name+"=http://"+webAddress)
		}
		c.env = append(c.env, "NODE_USE_ENV_PROXY=1")
	}
	if c.shown == "" {
		c.shown = printable(c.argv)
	}
	c.argv = slices.Concat(argv, []string{"--chdir", c.dir, "--", f.self, "project", "inside", "--"}, c.argv)
	c.files = []*os.File{file}
	return c, cage{clean: clean, closed: closed, dial: func(ctx context.Context, port int) (net.Conn, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", in)
		if err != nil {
			return nil, err
		}
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		answer := make([]byte, 1)
		_, _ = conn.Write([]byte(strconv.Itoa(port) + "\n"))
		if n, err := conn.Read(answer); err != nil || n != 1 || answer[0] != '\n' {
			_ = conn.Close()
			return nil, errors.New("the port of the command does not answer")
		}
		return conn, nil
	}}, nil
}

// listen opens a socket that stays at its path when this process closes its own end.
func listen(at string) (*net.UnixListener, error) {
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: at, Net: "unix"})
	if err != nil {
		return nil, errors.New("сокет запуска не открылся")
	}
	l.SetUnlinkOnClose(false)
	return l, nil
}

func developerBins() []string { return nil }

func developerEnv() []string { return nil }

func onlyOffers(string) bool { return false }
