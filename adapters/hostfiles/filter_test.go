package hostfiles

import (
	"errors"
	"strings"
	"testing"
)

func TestFilterRefusesEveryComponentCaseInsensitively(t *testing.T) {
	f := Filter{Names: []string{"Secrets"}, Paths: []string{"Hooks/Pre-Commit"}}
	refused := []string{
		".git/config", "a/.GIT/HEAD", "sub/.Git", ".env", "a/.ENV.local", "x/.envrc", "deep/dir/key.PEM", "k.Key", "cert.P12",
		"id_rsa", "a/ID_RSA.pub", "Auth.JSON", "a/b/auth.json", "credentials", "x/Credentials.json", ".NPMRC", "a/.netrc",
		"secrets/a.txt", "a/SECRETS", "a/Secrets/b", "hooks/pre-commit", "HOOKS/PRE-COMMIT/x",
	}
	for _, p := range refused {
		comps, err := splitRel(p)
		if err != nil {
			t.Fatalf("%q: %v", p, err)
		}
		if err := f.Check(comps); !errors.Is(err, ErrRefusedName) {
			t.Errorf("%q: got %v, want refused_name", p, err)
		}
	}
	for _, p := range []string{"readme.md", "src/main.go", "a/b/env.txt", "keys.txt", "pem", "hooks/other", "a/hooks/pre-commit", "git/config", "id_dsa"} {
		comps, _ := splitRel(p)
		if err := f.Check(comps); err != nil {
			t.Errorf("%q: unexpectedly refused: %v", p, err)
		}
	}
}

func TestSplitRelRefusesOutsideTheRoot(t *testing.T) {
	for _, p := range []string{"", "/etc/passwd", "..", "a/../b", "../a", "a/..", "a\x00b"} {
		if _, err := splitRel(p); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("%q: got %v, want outside_root", p, err)
		}
	}
	comps, err := splitRel("./a//b/./c")
	if err != nil || strings.Join(comps, "/") != "a/b/c" {
		t.Fatalf("got %v %v", comps, err)
	}
}

func TestSafeName(t *testing.T) {
	long := strings.Repeat("я", 200) + ".pdf"
	cases := map[string]string{
		"report.pdf":                   "report.pdf",
		"../../etc/passwd":             "passwd",
		`C:\dir\sub\a b.txt`:           "a_b.txt",
		".bashrc":                      "bashrc",
		"...hidden.tar.gz":             "hidden.tar.gz",
		"":                             "file",
		"..":                           "file",
		"name.":                        "name",
		"Отчёт 2026.xlsx":              "Отчёт_2026.xlsx",
		"a\x00b\nc.txt":                "a_b_c.txt",
		"x." + strings.Repeat("e", 40): "x." + strings.Repeat("e", 15),
	}
	for in, want := range cases {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
	got := SafeName(long)
	if len(got) > 96+16 || !strings.HasSuffix(got, ".pdf") {
		t.Errorf("long name: %q (%d bytes)", got, len(got))
	}
	for _, c := range []string{"/", "\\", "\x00"} {
		if strings.Contains(SafeName("a"+c+"b"+c+"c.txt"), c) {
			t.Errorf("separator %q survived", c)
		}
	}
}

func TestValidID(t *testing.T) {
	good := "0a1b2c3d-0000-4000-8000-0123456789ab"
	if !ValidID(good) {
		t.Fatal("canonical id refused")
	}
	for _, bad := range []string{"", "../x", strings.ToUpper(good), good + "x", strings.Replace(good, "-", "_", 1), "0a1b2c3d-0000-4000-8000-0123456789ag", ".tmp-0123"} {
		if ValidID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestErrorIsMatchesReasonOnly(t *testing.T) {
	err := refuse(ReasonTooLarge, "x %d", 1)
	if !errors.Is(err, ErrTooLarge) || errors.Is(err, ErrStoreFull) {
		t.Fatal("reason matching broken")
	}
	if r, ok := ReasonOf(err); !ok || r != ReasonTooLarge {
		t.Fatal("ReasonOf")
	}
}

// HF-7.

func TestFilterIgnoresUnicodeNormalizationAndFoldsCase(t *testing.T) {
	f := Filter{Names: []string{"café", "Straße"}, Paths: []string{"Doc/Résumé"}}
	for _, p := range []string{
		"café/x",        // NFD for a protected NFC name
		"CAFÉ",          // NFD and upper case
		"a/CAFÉ",         // NFC, upper case
		"STRASSE/x",      // full case folding (ß = ss)
		"doc/résumé/x", // a protected path in NFD
		"DOC/RÉSUMÉ",     // and upper case
		"x/.KEY",         // built-in rule, still case-insensitive
		"x/id_rsa",
	} {
		comps, err := splitRel(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Check(comps); !errors.Is(err, ErrRefusedName) {
			t.Errorf("%q: got %v, want refused_name", p, err)
		}
	}
	// The protected name in NFD form refuses its NFC spelling too.
	g := Filter{Names: []string{"café"}}
	comps, _ := splitRel("café")
	if err := g.Check(comps); !errors.Is(err, ErrRefusedName) {
		t.Errorf("got %v", err)
	}
	comps, _ = splitRel("cafes")
	if err := f.Check(comps); err != nil {
		t.Errorf("an unrelated name was refused: %v", err)
	}
}
