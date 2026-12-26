//go:build darwin

package processhost

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func sessionProcesses(ctx context.Context) ([]sessionProcess, error) {
	pids, err := darwinProcessIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list process identifiers: %w", err)
	}
	processes := make([]sessionProcess, 0, len(pids))
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if pid <= 0 {
			continue
		}
		p, err := sessionProcessByPID(int(pid))
		if err != nil {
			return nil, fmt.Errorf("read process %d identity: %w", pid, err)
		}
		if p.pid > 0 {
			processes = append(processes, p)
		}
	}
	return processes, ctx.Err()
}

// darwinProcessIDs calls proc_listpids through proc_info so process enumeration needs neither cgo nor a subprocess.
func darwinProcessIDs(ctx context.Context) ([]int32, error) {
	const (
		procInfoListPIDs = 1
		procAllPIDs      = 1
		pidBytes         = 4
		pidListMaxBytes  = 8 << 20
	)
	size, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoListPIDs, procAllPIDs, 0, 0, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	for size >= pidBytes && size <= pidListMaxBytes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pids := make([]int32, (size+pidBytes-1)/pidBytes)
		written, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoListPIDs, procAllPIDs, 0, 0,
			uintptr(unsafe.Pointer(&pids[0])), size) //nolint:gosec // G103: the synchronous syscall writes at most size bytes into this nonempty int32 buffer.
		if errno != 0 {
			return nil, errno
		}
		if written < size {
			return pids[:written/pidBytes], nil
		}
		size *= 2
	}
	return nil, errors.New("process identifier list out of bounds")
}

func sessionProcessByPID(pid int) (sessionProcess, error) {
	p, _, err := darwinProcessIdentity(pid)
	if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES) {
		return p, err
	}
	// KERN_PROC_PID can describe a process's ancestry even when it withholds the PID version needed to signal it.
	row, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if errors.Is(err, unix.EIO) || errors.Is(err, unix.ESRCH) {
		return sessionProcess{}, nil
	}
	if err != nil {
		return sessionProcess{}, err
	}
	const zombie = 5
	start := row.Proc.P_starttime
	if start.Sec <= 0 || row.Proc.P_stat == zombie {
		return sessionProcess{}, nil
	}
	return sessionProcess{
		pid: int(row.Proc.P_pid), parent: int(row.Eproc.Ppid),
		owned:    int(row.Eproc.Ucred.Uid) == os.Geteuid() && int(row.Eproc.Pcred.P_ruid) == os.Getuid(),
		identity: sessionIdentity{start: [2]int64{start.Sec, int64(start.Usec)}},
	}, nil
}

// darwinProcessIdentity reads PROC_PIDT_BSDINFOWITHUNIQID for the owner, parent, start time and PID version in one lookup.
func darwinProcessIdentity(pid int) (sessionProcess, uint32, error) {
	const (
		procInfoPIDInfo        = 2
		procPIDBSDInfoUniqueID = 18
		zombie                 = 5
	)
	var info struct {
		flags, status, exitStatus  uint32
		pid, parent, uid, gid      uint32
		realUID, realGID           uint32
		savedUID, savedGID, unused uint32
		command                    [16]byte
		name                       [32]byte
		files, group, jobs         uint32
		tty, ttyGroup, nice        uint32
		startSecond, startMicrosec uint64
		uuid                       [16]byte
		uniqueID, parentUniqueID   uint64
		pidVersion                 uint32
		parentPIDVersion           uint32
		reserved                   [2]uint64
	}
	size, _, err := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoPIDInfo, uintptr(pid), procPIDBSDInfoUniqueID, 0,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)) //nolint:gosec // G103: the kernel fills this pointer-free record using its exact byte size.
	if err == syscall.ESRCH {
		return sessionProcess{}, 0, nil
	}
	if err != 0 {
		return sessionProcess{}, 0, err
	}
	if size != unsafe.Sizeof(info) || int(info.pid) != pid {
		return sessionProcess{}, 0, errors.New("incomplete process identifier")
	}
	if info.status == zombie {
		return sessionProcess{}, 0, nil
	}
	sec, usec := info.startSecond, info.startMicrosec
	if sec > math.MaxInt64 || usec > math.MaxInt64 {
		return sessionProcess{}, 0, errors.New("process start time out of range")
	}
	return sessionProcess{
		pid: pid, parent: int(info.parent),
		owned:    int(info.uid) == os.Geteuid() && int(info.realUID) == os.Getuid(),
		identity: sessionIdentity{start: [2]int64{int64(sec), int64(usec)}},
	}, info.pidVersion, nil
}

func signalSessionProcess(p sessionProcess, signal syscall.Signal) error {
	// PROC_INFO_CALL_SIGNAL_AUDITTOKEN verifies the PID and its version in the kernel while acquiring the process reference.
	const procInfoSignalAuditToken = 0x11
	pid := p.pid
	if pid <= 0 || pid > math.MaxInt32 {
		return syscall.EINVAL
	}
	current, version, err := darwinProcessIdentity(pid)
	if err != nil || !current.owned || current.identity != p.identity {
		return err
	}
	var token [8]uint32
	token[5] = uint32(pid)
	token[7] = version
	_, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoSignalAuditToken, 0, uintptr(signal), 0,
		uintptr(unsafe.Pointer(&token[0])), unsafe.Sizeof(token)) //nolint:gosec // G103: the synchronous syscall reads exactly one fixed-size audit token.
	switch errno {
	case 0:
		return nil
	case syscall.EINVAL, syscall.ENOTSUP, syscall.ENOSYS:
		// A kernel older than the call: the identity was read a moment ago, so only that moment is left to chance.
		return syscall.Kill(pid, signal)
	default:
		return errno
	}
}

// bootID names this boot by the boot time that the kernel reports (kern.boottime: seconds and microseconds).
func bootID() (string, error) {
	raw, err := unix.SysctlRaw("kern.boottime")
	if err != nil {
		return "", fmt.Errorf("read boot time: %w", err)
	}
	if len(raw) < 12 {
		return "", errors.New("read boot time: short value")
	}
	sec := binary.NativeEndian.Uint64(raw[0:8])
	usec := binary.NativeEndian.Uint32(raw[8:12])
	return fmt.Sprintf("%d.%d", sec, usec), nil
}

// readProcessEnv returns the environment that process pid started with, as KERN_PROCARGS2 holds it for the processes of
// this user. A process that has exited returns errProcessGone.
func readProcessEnv(pid int) ([]string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) || syscall.Kill(pid, 0) == syscall.ESRCH {
			return nil, errProcessGone
		}
		return nil, fmt.Errorf("read environment of process %d: %w", pid, err)
	}
	return parseProcArgs2(raw)
}

// parseProcArgs2 reads the environment out of a KERN_PROCARGS2 value: argc, the executable path, NUL padding, argc
// arguments, and then the environment strings, each NUL-terminated.
func parseProcArgs2(raw []byte) ([]string, error) {
	if len(raw) < 4 {
		return nil, errors.New("read environment: short value")
	}
	argc := int(binary.NativeEndian.Uint32(raw[:4]))
	rest := raw[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, errors.New("read environment: no executable path")
	}
	rest = bytes.TrimLeft(rest[i:], "\x00")
	for range argc {
		i = bytes.IndexByte(rest, 0)
		if i < 0 {
			return nil, errors.New("read environment: truncated arguments")
		}
		rest = rest[i+1:]
	}
	var env []string
	for len(rest) > 0 {
		i = bytes.IndexByte(rest, 0)
		if i < 0 {
			break
		}
		if i > 0 {
			env = append(env, string(rest[:i]))
		}
		rest = rest[i+1:]
	}
	return env, nil
}
