package agentlauncher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// maxSyncPayload bounds the oauth object handed to credential-sync; the launcher refuses more.
const maxSyncPayload = 64 << 10

// syncBusy is the root launcher's exit status for Claude's storage lock held by another writer;
// the write is tried again later.
const syncBusy = 75

// syncRefused is the root launcher's exit status for a refused write.
const syncRefused = 126

// SyncBusyError reports that the launcher could not take Claude's .storage-write lock (exit 75).
// The copy is unchanged and the caller tries again on its next tick.
type SyncBusyError struct{}

// Error implements error with a fixed text: it names no folder and no value.
func (SyncBusyError) Error() string { return "agent isolation: credential sync lock busy" }

// Busy marks the error for the host application, which recognises it by this method.
func (SyncBusyError) Busy() bool { return true }

// CredentialSync writes the Claude oauth copy of a session into its CLI folder through the root
// launcher (IMPL-059 B2b-2): `credential-sync --session-root R --cli C --principal P`, with the
// value of claudeAiOauth on the private stdin (never in argv or the environment). oauth is the
// object {"claudeAiOauth": {...}}; it must not carry a refresh token, which the launcher also
// checks. Exit 75 is [SyncBusyError] (lock held, retry later) and exit 126 a refusal.
func (l *Launcher) CredentialSync(ctx context.Context, sessionRoot, cliFolder, principal string, oauth []byte) error {
	if principal == "" || !l.underSessions(sessionRoot) || !l.underSessions(cliFolder) || !strings.HasPrefix(cliFolder, sessionRoot+"/") {
		return errors.New("agent isolation: credential sync needs a principal and a folder in its session root")
	}
	if len(oauth) == 0 || len(oauth) > maxSyncPayload {
		return errors.New("agent isolation: credential sync payload has an invalid size")
	}
	var shape map[string]map[string]json.RawMessage
	if json.Unmarshal(oauth, &shape) != nil || len(shape) != 1 || shape["claudeAiOauth"] == nil {
		return errors.New("agent isolation: credential sync payload is not a claudeAiOauth object")
	}
	for _, forbidden := range []string{"refreshToken", "refreshTokenExpiresAt"} {
		if _, ok := shape["claudeAiOauth"][forbidden]; ok {
			return errors.New("agent isolation: credential sync payload carries a refresh token")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, loginAccessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "credential-sync", "--session-root", sessionRoot, "--cli", cliFolder, "--principal", principal) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates every argument
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	cmd.Stdin = bytes.NewReader(oauth)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		switch exit.ExitCode() {
		case syncBusy:
			return SyncBusyError{}
		case syncRefused:
			return errors.New("agent isolation: credential sync refused")
		}
		return fmt.Errorf("agent isolation: credential sync failed (exit %d)", exit.ExitCode())
	}
	return errors.New("agent isolation: credential sync not run")
}
