package main

const (
	minTurnMemoryKB = 2 << 20
	maxTurnMemoryKB = 8 << 20
)

// turnMemoryKB is how much memory one turn may take on the computer of a person whose memory is total bytes: half of it, at least
// 2 GB and at most 8 (D-223). Tests and builds of a project run inside the turn. A size the system does not tell is the least.
func turnMemoryKB(total uint64) int {
	return int(min(max(total/2/1024, minTurnMemoryKB), maxTurnMemoryKB)) // at most 8 GB in KB
}
