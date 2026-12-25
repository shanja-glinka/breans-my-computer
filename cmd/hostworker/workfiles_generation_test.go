package main

import "testing"

// The file calls of the computer carry no generation before the worker that holds it is built, and follow the generation of the worker
// once it is set (IMPL-084 phase 4-O4 C3).
func TestRegistrationGenerationFollowsTheWorkerOnceSet(t *testing.T) {
	var g registrationGeneration
	if got := g.value(); got != 0 {
		t.Fatalf("before the worker is built the generation is %d, want 0", got)
	}
	gen := int64(3)
	g.set(func() int64 { return gen })
	if got := g.value(); got != 3 {
		t.Fatalf("the generation is %d, want 3", got)
	}
	gen = 4
	if got := g.value(); got != 4 {
		t.Fatalf("after a re-registration the generation is %d, want 4", got)
	}
}
