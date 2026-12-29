package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

const variablesUsage = "Usage: breans variables [list | remove NAME | set NAME [--kind secret|token|password] [--purpose TEXT] [--addresses HOST,...|'*']]. Supply the value on standard input only."

func variablesAction(args []string) int {
	cfg, err := config.LoadHostWorker()
	if err != nil || cfg.HostID == "" || cfg.PersonalKeyRoot == "" || cfg.VaultKeyID != config.DeviceVaultID {
		say(os.Stderr, "The computer is not connected.")
		return 1
	}
	registry := personalkey.NewVariableRegistry(cfg.PersonalKeyRoot, cfg.HostID, nil)
	return variablesCommand(registry, args, os.Stdin, os.Stdout, os.Stderr)
}

func variableOptions(args []string) (ws1.Variable, bool) {
	if len(args) == 0 || len(args)%2 == 0 {
		return ws1.Variable{}, false
	}
	v := ws1.Variable{Name: args[0], Kind: "secret", Purpose: args[0]}
	seen := map[string]bool{}
	for i := 1; i < len(args); i += 2 {
		option, value := args[i], args[i+1]
		if seen[option] {
			return ws1.Variable{}, false
		}
		seen[option] = true
		switch option {
		case "--purpose":
			v.Purpose = value
		case "--kind":
			v.Kind = value
		case "--addresses":
			v.Addresses = strings.Split(value, ",")
		default:
			return ws1.Variable{}, false
		}
	}
	return v, v.Valid()
}

func variablesCommand(registry *variables.Registry, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	refusal := ""
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		items, err := registry.List()
		if err != nil {
			refusal = ws1.DevicesRefusedStore
			break
		}
		if len(items) == 0 {
			say(stdout, "No variables.")
		}
		for _, v := range items {
			addresses := strings.Join(v.Addresses, ",")
			if addresses == "" {
				addresses = "-"
			}
			sayf(stdout, "%s  %s  %s  %s\n", v.Name, v.Kind, addresses, v.Purpose)
		}
		return 0
	case len(args) == 2 && args[0] == "remove" && ws1.ValidVariableName(args[1]):
		refusal = registry.Remove(args[1])
	case len(args) >= 2 && args[0] == "set":
		v, ok := variableOptions(args[1:])
		if !ok {
			say(stderr, variablesUsage)
			return 2
		}
		line, err := readVariable(stdin, stderr)
		defer clear(line)
		if err != nil {
			refusal = ws1.DevicesRefusedInvalid
			break
		}
		value := bytes.TrimSuffix(line, []byte("\n"))
		if len(value) < len(line) {
			value = bytes.TrimSuffix(value, []byte("\r"))
		}
		refusal = registry.Set(v, value)
	default:
		say(stderr, variablesUsage)
		return 2
	}
	if refusal != "" {
		say(stderr, "Cannot update or open variables.", refusal)
		return 1
	}
	say(stdout, "Done.")
	return 0
}

// readVariable never prompts before validating the options and terminal mode.
// A pipe or file must contain exactly one value, with an optional line ending.
func readVariable(stdin io.Reader, stderr io.Writer) ([]byte, error) {
	const limit = variables.MaxValueBytes + 3
	if file, ok := stdin.(*os.File); ok {
		stat, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if stat.Mode()&os.ModeCharDevice != 0 {
			// The shim hides input and restores it on exit. Direct terminal invocations
			// of the executable must not read a credential while the terminal echoes.
			cmd := exec.CommandContext(context.Background(), "/bin/stty", "-a")
			cmd.Stdin = file
			mode, err := cmd.Output()
			if err != nil || !slices.Contains(strings.Fields(strings.ReplaceAll(string(mode), ";", " ")), "-echo") {
				return nil, errors.New("terminal input is not hidden")
			}
			say(stderr, "Paste the value and press Enter. Input is hidden.")
			line, err := bufio.NewReaderSize(stdin, limit).ReadSlice('\n')
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return line, err
		}
	}
	return io.ReadAll(io.LimitReader(stdin, limit))
}
