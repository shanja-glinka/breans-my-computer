package awake

import "strconv"

// commands is caffeinate against idle sleep, on battery too. It also ends by itself with the program it is told to watch.
func commands(pid int) [][]string {
	return [][]string{{"/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(pid)}}
}
