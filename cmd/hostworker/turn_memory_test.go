package main

import "testing"

func TestATurnTakesHalfOfThePersonalComputer(t *testing.T) {
	const gb = 1 << 30
	for total, want := range map[uint64]int{0: 2 << 20, 3 * gb: 2 << 20, 8 * gb: 4 << 20, 64 * gb: 8 << 20} {
		if got := turnMemoryKB(total); got != want {
			t.Errorf("%d GB: %d KB, want %d", total/gb, got, want)
		}
	}
	if totalMemory() == 0 {
		t.Error("the memory of this computer is not told")
	}
}
