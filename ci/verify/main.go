// The public verifier deliberately has no signing command.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

func newFlags(name string) *flag.FlagSet {
	return flag.NewFlagSet(name, flag.ContinueOnError)
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	return nil
}

func loadTrust(path string) (personalrelease.KeySet, error) {
	file, err := os.Open(path) //nolint:gosec // the trust list that the caller names
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, personalrelease.MaxKeyFileBytes+1))
	if err != nil {
		return nil, err
	}
	keys, err := personalrelease.ParseKeySet(data)
	if err == nil && len(keys) == 0 {
		err = errors.New("empty public trust list")
	}
	return keys, err
}

func main() {
	if len(os.Args) < 2 || os.Args[1] != "verify-manifest" {
		fmt.Fprintln(os.Stderr, "expected verify-manifest")
		os.Exit(2)
	}
	if err := cmdVerifyManifest(os.Args[2:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
