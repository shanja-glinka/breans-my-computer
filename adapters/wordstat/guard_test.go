package wordstat

import (
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
)

func TestWordstatGuardProtectsPrivateTextAndQuota(t *testing.T) {
	t.Parallel()
	d, err := ownerdesk.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := d.NoteRead(t.Context(), "private", now); err != nil {
		t.Fatal(err)
	}
	if err := d.NotePage(t.Context(), "public", now); err != nil {
		t.Fatal(err)
	}
	call := func(request string, work bool, addresses []string, when time.Time) error {
		return Admit(t.Context(), d, request, work, []string{"workcore", "demand", "top", "boots", "all", "5"},
			map[string]string{clisupport.DemandKey: "synthetic"}, addresses, when)
	}
	for _, req := range []string{"private", ""} {
		if call(req, false, []string{Host}, now) == nil {
			t.Fatalf("unbound or private request accepted: %s", req)
		}
	}
	if call("private", true, []string{Host}, now) == nil || call("public", false, nil, now) == nil || call("public", false, []string{"other.invalid"}, now) == nil {
		t.Fatal("mixed scope or denied address accepted")
	}
	if err := call("public", false, []string{Host}, now); err != nil {
		t.Fatal(err)
	}
	if err := d.NoteRead(t.Context(), WorkRequest("private"), now); err != nil {
		t.Fatal(err)
	}
	for _, req := range []string{"", WorkRequest("private"), workPrefix} {
		if call(req, true, []string{Host}, now) == nil {
			t.Fatalf("unbound or private Work request accepted: %s", req)
		}
	}
	if err := call(WorkRequest("fresh"), true, []string{"*"}, now); err != nil {
		t.Fatal(err)
	}
}

func TestWordstatRefusesBadInputBeforeSpendingQuota(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"top", "boots", "all", "0"},
		{"top", "boots", "all", "2001"},
		{"top", "boots", "city", "1"},
		{"trend", "boots", "all", "year"},
		{"regions", "  "},
		{"regions", "a\nb"},
		{"regions", "x", "extra"},
		{"setup", "x"},
	} {
		if _, err := Parse(args, time.Now()); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if _, err := New("", ""); err == nil {
		t.Fatal("missing credential accepted")
	}
}
