package fakecli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// Login is the fake login flow of HOST_FAKE: it shows a fixed challenge,
// waits for the operator's callback URL (synthetic input completes it) or the
// delay, then writes a synthetic credential file into the candidate home.
// No provider is contacted.
type Login struct {
	// File is the credential file name of the imitated provider.
	File  string
	Delay time.Duration
}

var _ ports.LoginFlow = (*Login)(nil)

// errEmptyHome refuses a fake login with no home directory to write the credential file into.
var errEmptyHome = errors.New("fake login needs a home directory to write its credential file into")

// Login implements [ports.LoginFlow].
func (l *Login) Login(ctx context.Context, home string, challenge func(ports.LoginChallenge), input <-chan string) (ports.LoginResult, error) {
	if home == "" {
		// A login that keeps nothing (the owner's own login on a personal computer passes no home) has no place for the file, and the
		// working directory of the process is never it.
		return ports.LoginResult{}, errEmptyHome
	}
	challenge(ports.LoginChallenge{VerificationURL: "https://auth.openai.com/authorize?fake=true", ExpiresAt: time.Now().Add(10 * time.Minute), NeedsInput: true})
	delay := l.Delay
	if delay <= 0 {
		delay = 30 * time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ports.LoginResult{}, ctx.Err()
	case _, ok := <-input:
		if !ok {
			return ports.LoginResult{}, context.Canceled
		}
	case <-timer.C:
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return ports.LoginResult{}, err
	}
	body := []byte(`{"fake":true,"issued":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`)
	if err := safefile.Write(filepath.Join(home, l.File), body, 0o600); err != nil {
		return ports.LoginResult{}, err
	}
	return ports.LoginResult{Verified: true, AccountLabel: "fake account"}, nil
}
