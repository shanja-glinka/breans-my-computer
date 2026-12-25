package workruntime

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
)

// TestMemToolsListsEveryWorkForAnEmptyWorkID keeps the fake of the tool store true to the real one: an empty work id lists all.
func TestMemToolsListsEveryWorkForAnEmptyWorkID(t *testing.T) {
	tools := newMemTools()
	tool := workrole.Tool{Name: "a_tool", Purpose: "p", WhenToUse: "w", Command: "/bin/echo a"}
	tools.owners["w1"] = "owner"
	tools.byWork["w1"] = map[string][]workrole.Tool{"dev": {tool}}
	if got, err := tools.RoleTools(context.Background(), "", ""); err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestCapToolOutputCutsOnARuneBoundary(t *testing.T) {
	long := strings.Repeat("я", MaxToolOutputToAgent) // two bytes a rune
	got, cut := capToolOutput(long, false)
	if !cut || len(got) > MaxToolOutputToAgent || !utf8.ValidString(got) {
		t.Fatalf("len %d cut %v valid %v", len(got), cut, utf8.ValidString(got))
	}
	if short, cut := capToolOutput("hi", false); short != "hi" || cut {
		t.Fatalf("%q %v", short, cut)
	}
	if _, cut := capToolOutput("hi", true); !cut {
		t.Fatal("a cut of the executor was lost")
	}
}
