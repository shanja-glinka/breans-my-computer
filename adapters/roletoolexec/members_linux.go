//go:build linux

package roletoolexec

import (
	"bytes"
	"os"
	"slices"
	"strconv"
)

// memberScans bounds the listings liveMembers makes to find two that agree.
const memberScans = 8

// liveMembers counts the processes of the group pgid that still run, its ended leader and every other process that ended aside. A
// listing of /proc is no snapshot: a process born after the listing of the directories, whose parent ended before its stat was read,
// is missed. So the processes are listed until two listings in a row name the same processes, and errMembersUnsettled is returned
// when none do; a chain that forks and ends between every two listings may still be missed by both, which Run catches once the
// program is collected (groupEmptied).
func liveMembers(pgid int) (int, error) {
	prev, err := scanMembers(pgid)
	if err != nil {
		return 0, err
	}
	for range memberScans {
		pids, err := scanMembers(pgid)
		if err != nil {
			return 0, err
		}
		if slices.Equal(pids, prev) {
			return len(pids), nil
		}
		prev = pids
	}
	return 0, errMembersUnsettled
}

// scanMembers is one listing of /proc: the PIDs of the running members of the group, in the order of the listing; the state and the
// group of every process are read from /proc/<pid>/stat.
func scanMembers(pgid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == pgid {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat") // a file of the kernel named by a PID
		if err != nil {
			continue // the process ended between the listing and the read
		}
		// The name of the program is in parentheses and may hold anything; the fields after the last one are fixed.
		rest := raw[bytes.LastIndexByte(raw, ')')+1:]
		fields := bytes.Fields(rest)
		if len(fields) < 3 {
			continue
		}
		group, err := strconv.Atoi(string(fields[2]))
		if err == nil && group == pgid && string(fields[0]) != "Z" && string(fields[0]) != "X" {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
