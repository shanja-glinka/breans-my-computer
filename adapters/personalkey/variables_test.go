package personalkey

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

func TestVariableVaultUpgradeAndPairing(t *testing.T) {
	const host = "test-host"
	root := filepath.Join(t.TempDir(), "machine")
	platform := syntheticProtector{}
	signing, err := deviceKey(root, machine, true, platform)
	if err != nil {
		t.Fatal(err)
	}
	store := Store{root: root, keyID: config.DeviceVaultID, keys: map[string][]byte{config.DeviceVaultID: signing}, file: deviceFile}
	if _, err := store.Create(host); err != nil {
		t.Fatal(err)
	}
	envelopePath := filepath.Join(root, envelopeFile)
	readEnvelope := func() envelope {
		t.Helper()
		raw, err := os.ReadFile(envelopePath)
		var e envelope
		if err != nil || json.Unmarshal(raw, &e) != nil {
			t.Fatal("missing envelope")
		}
		return e
	}
	original := readEnvelope()
	delete(original.Keys, variablePurpose)
	raw, err := json.Marshal(original)
	if err != nil || writePrivate(root, envelopePath, raw, true) != nil {
		t.Fatal("fixture setup failed")
	}
	vault := variableVault{root, host, platform}
	registry := variables.New(host, nil, vault)
	const canary = "vault-canary-value"
	// Both paths share the file lock, including the first use of an upgraded device.
	var group sync.WaitGroup
	for _, name := range []string{"ONE", "TWO"} {
		group.Go(func() {
			v := ws1.Variable{Name: name, Purpose: "Example", Kind: "token"}
			if refusal := registry.Set(v, []byte(canary)); refusal != "" {
				t.Error(refusal)
			}
		})
	}
	group.Wait()
	upgraded := readEnvelope()
	if len(platform) != 1 || len(upgraded.Keys[variablePurpose]) == 0 {
		t.Fatal("missing variable key")
	}
	for _, purpose := range []string{machine, telegram, provider} {
		if !bytes.Equal(upgraded.Keys[purpose], original.Keys[purpose]) {
			t.Fatal("upgrade changed an existing key")
		}
	}
	path := filepath.Join(root, variableFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("unsafe storage permissions")
	}
	sealed, err := os.ReadFile(path)
	if err != nil || bytes.Contains(sealed, []byte(canary)) {
		t.Fatal("unsealed value")
	}
	ctx, cancel := context.WithCancel(t.Context())
	err = vault.Access(ctx, func(_ *ecdh.PrivateKey, s *variables.State) bool {
		delete(s.Entries, "ONE")
		s.Revision++
		cancel()
		return true
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled change was published")
	}
	err = vault.Access(t.Context(), func(private *ecdh.PrivateKey, s *variables.State) bool {
		if bytes.Contains(sealed, private.Bytes()) || s.Revision != 2 {
			t.Fatal("unsealed key or lost write")
		}
		return false
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted := variables.New(host, nil, variableVault{root, host, platform})
	values, _, err := restarted.Resolve([]string{"ONE", "TWO"})
	if err != nil || values["ONE"] != canary || values["TWO"] != canary {
		t.Fatal("restart lost values")
	}
	if _, err := variables.New(host, nil, variableVault{root, host, syntheticProtector{}}).List(); err == nil {
		t.Fatal("copied directory opened")
	}
	damaged := bytes.Clone(sealed)
	damaged[len(damaged)-1] ^= 1
	if writePrivate(root, path, damaged, true) != nil {
		t.Fatal("corrupt fixture failed")
	}
	if _, err := registry.List(); err == nil {
		t.Fatal("damaged vault accepted")
	}
	if writePrivate(root, path, sealed, true) != nil {
		t.Fatal("restore failed")
	}
	if err := os.Remove(filepath.Join(root, deviceFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.List(); err == nil {
		t.Fatal("unpaired vault opened")
	}
	if _, err := store.Create(host); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.List(); err == nil {
		t.Fatal("new pairing inherited variables")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if items, err := registry.List(); err != nil || len(items) != 0 {
		t.Fatal("reset failed")
	}
}
