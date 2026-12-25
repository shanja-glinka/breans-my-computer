package hostworker_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// testSigner signs the releases of the safe-moment fixtures; deferred activation checks the signed manifest of the
// directory it switches to.
var testSigner = func() ed25519.PrivateKey {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return priv
}()

// testKeys is the built-in key set that trusts testSigner.
func testKeys() personalrelease.KeySet {
	return personalrelease.KeySet{{N: 1, Pub: testSigner.Public().(ed25519.PublicKey)}}
}

// stageSigned writes a complete, signed release directory of the given serial.
func stageSigned(t *testing.T, l personalupdate.Layout, serial uint64) {
	t.Helper()
	dir := l.Version(testLabel, serial)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("shim serial " + string(rune('0'+serial%10)) + "\n")
	sum := sha256.Sum256(content)
	m := personalrelease.Manifest{Release: testLabel, Serial: serial, Files: []personalrelease.File{{Name: "shim.sh", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}}}
	raw, err := personalrelease.EncodeManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"shim.sh":          content,
		"release.json":     raw,
		"release.json.sig": personalrelease.EncodeSignature(ed25519.Sign(testSigner, raw)),
		"complete":         []byte("ok\n"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// mustManifest returns the signed manifest bytes of a staged release.
func mustManifest(t *testing.T, l personalupdate.Layout, serial uint64) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(l.Version(testLabel, serial), "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// requestSigned records a deferred request bound to the signed manifest of the staged release.
func requestSigned(t *testing.T, l personalupdate.Layout, serial uint64, manual bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(l.Version(testLabel, serial), "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.State().SetVerifiedRequest(testLabel, serial, raw, manual); err != nil {
		t.Fatal(err)
	}
}
