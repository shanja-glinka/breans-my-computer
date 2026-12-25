package hostworker

import "testing"

func TestTypeableDropsControlCharacters(t *testing.T) {
	t.Parallel()
	got := typeable("лог\x1b[201~ ok\x03\tтаб\nстрока\u009b\x7f")
	if want := "лог[201~ ok\tтаб\nстрока"; got != want {
		t.Fatalf("typeable = %q, want %q", got, want)
	}
}
