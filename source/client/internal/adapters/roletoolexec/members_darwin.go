//go:build darwin

package roletoolexec

import "golang.org/x/sys/unix"

// liveMembers counts the processes of the group pgid that still run, its ended leader and every other process that ended aside:
// the kernel lists the processes of a group (kern.proc.pgrp) with their state.
func liveMembers(pgid int) (int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range procs {
		if int(p.Proc.P_pid) != pgid && p.Proc.P_stat != darwinZombie {
			n++
		}
	}
	return n, nil
}
