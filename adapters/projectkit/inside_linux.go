package projectkit

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/tlshello"
)

// webSocket is where an installation finds the proxy of this computer, webAddress where its programs look for it: they speak to an
// address and know no sockets of files.
//
// portsFile is the file of this process with the socket through which this computer reaches the ports of the command.
const (
	portsFile  = beganFile + 1
	webSocket  = "/run/breans/out.sock"
	webAddress = "127.0.0.1:3128"
)

// enter starts the command in the network of its own and stays beside it: it carries the connections of this computer to the ports of the
// command and the ones of an installation to the proxy. It ends with the exit code of the command.
func enter(argv []string, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	ports, err := net.FileListener(os.NewFile(portsFile, "ports"))
	if err != nil {
		return fail(err)
	}
	_ = syscall.Close(portsFile)
	go serve(ports, toPort)
	if _, err := os.Stat(webSocket); err == nil {
		web, err := net.Listen("tcp", webAddress) //nolint:noctx // it lives as long as this process
		if err != nil {
			return fail(err)
		}
		go serve(web, func(conn net.Conn) {
			out, err := net.Dial("unix", webSocket) //nolint:noctx // the proxy bounds its connections
			if err != nil {
				_ = conn.Close()
				return
			}
			tlshello.Join(conn, out)
		})
	}
	// The signals of the group reach the command too; this process ends after it, with its code.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	if err := began(); err != nil {
		return fail(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // the command the kit chose
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	if err != nil {
		_ = fail(err)
		return 127
	}
	return 0
}

func serve(l net.Listener, one func(net.Conn)) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go one(conn)
	}
}

// toPort reads the first line of a connection, the number of a port, and joins the rest with that port.
func toPort(conn net.Conn) {
	r := bufio.NewReader(io.LimitReader(conn, 8))
	line, err := r.ReadString('\n')
	port, numErr := strconv.ParseUint(strings.TrimSpace(line), 10, 16)
	if err != nil || numErr != nil || r.Buffered() > 0 {
		_ = conn.Close()
		return
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		up, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.FormatUint(port, 10)), 5*time.Second) //nolint:noctx // bounded
		if err == nil {
			if _, err := conn.Write([]byte{'\n'}); err != nil { // the port answers
				_ = up.Close()
				break
			}
			tlshello.Join(conn, up)
			return
		}
	}
	_ = conn.Close()
}
