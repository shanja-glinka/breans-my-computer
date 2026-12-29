package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

type cliVault struct {
	key   *ecdh.PrivateKey
	state variables.State
}

func (v *cliVault) Access(_ context.Context, fn func(*ecdh.PrivateKey, *variables.State) bool) error {
	fn(v.key, &v.state)
	return nil
}

func TestVariableCLIStdinOnly(t *testing.T) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	vault := &cliVault{key: key, state: variables.State{Entries: map[string]variables.Entry{}}}
	registry := variables.New("host", nil, vault)
	const canary = "cli-synthetic-value"
	command := func(code int, input string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if got := variablesCommand(registry, args, strings.NewReader(input), &out, &out); got != code || strings.Contains(out.String(), canary) {
			t.Fatal("unexpected exit code or input disclosed")
		}
		return out.String()
	}
	command(2, "", "set", "TEST_KEY", canary)
	command(2, "", "set", "TEST_KEY", "--value", canary)
	command(2, "", "set", "PATH")
	command(1, canary+"\nsecond", "set", "TEST_KEY")
	command(1, "short", "set", "TEST_KEY")
	command(1, strings.Repeat(canary, 1000), "set", "TEST_KEY")
	command(0, " "+canary+" \r\n", "set", "TEST_KEY", "--kind", "token", "--purpose", "Test", "--addresses", "example.test")
	if !strings.Contains(command(0, "", "list"), "TEST_KEY  token  example.test  Test") {
		t.Fatal("missing metadata")
	}
	values, _, err := registry.Resolve([]string{"TEST_KEY"})
	if err != nil || values["TEST_KEY"] != " "+canary+" " {
		t.Fatal("input modified")
	}
	command(0, "", "remove", "TEST_KEY")
	if strings.Contains(command(0, ""), "TEST_KEY") {
		t.Fatal("removal failed")
	}
}
