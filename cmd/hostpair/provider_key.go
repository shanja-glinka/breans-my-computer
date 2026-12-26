package main

import (
	"bufio"
	"errors"
	"io"
	"os"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

const actionProviderKey = "provider-key"

// runProviderKey operates on the local key folder only. It needs no enrollment credentials or network configuration.
func runProviderKey(mode, root, provider string, remove bool) error {
	if mode != modePersonal {
		return errors.New("provider-key is available only in personal mode")
	}
	if remove {
		return config.RemovePersonalProviderAPIKey(root, provider)
	}
	var input io.Reader = os.Stdin
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		// In the terminal the shell has already turned echo off. Enter ends
		// the input without requiring the person to close the terminal.
		input = terminalKeyLine{bufio.NewReader(os.Stdin)}
	}
	cipher, err := personalkey.ProviderCipher(root)
	if err != nil {
		return err
	}
	return config.StoreSealedProviderAPIKey(root, provider, input, cipher)
}

// terminalKeyLine treats Enter as EOF even when stdin itself stays open.
type terminalKeyLine struct {
	*bufio.Reader
}

func (line terminalKeyLine) Read(p []byte) (int, error) {
	for i := range p {
		b, err := line.ReadByte()
		if err != nil {
			return i, err
		}
		p[i] = b
		if b == '\n' {
			return i + 1, io.EOF
		}
	}
	return len(p), nil
}
