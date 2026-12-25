//go:build unix && !linux && !darwin

package roletoolexec

// liveMembers cannot list the processes of a group on this system; Run never stops a group here, because waitExited cannot hold
// the program (errUnproven).
func liveMembers(int) (int, error) { return 0, errUnproven }
