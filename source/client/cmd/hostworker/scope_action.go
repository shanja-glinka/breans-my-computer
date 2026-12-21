package main

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// approvedExecutorsLine is the text of an approved provider set for the program's launcher script: the executors separated by
// commas, or config.PersonalExecutorNone for a computer connected with its program alone (D-173).
func approvedExecutorsLine(executors []string) string {
	if len(executors) == 0 {
		return config.PersonalExecutorNone
	}
	return strings.Join(executors, ",")
}

// readApprovedScope asks the Orchestrator, signed with this computer's key, which providers the computer is approved for now
// and in which control state. The state "revoked" or "disconnected" is returned as read: the caller decides what it means.
func readApprovedScope(ctx context.Context, client *machinehttp.Client) (personalv1.ScopeResponse, error) {
	var out personalv1.ScopeResponse
	if err := client.Post(ctx, personalv1.ScopePath, hostv1.RouteClass, wire.V1(), &out); err != nil {
		return personalv1.ScopeResponse{}, err
	}
	if err := wire.CheckVersion(out.ContractVersion()); err != nil {
		return personalv1.ScopeResponse{}, err
	}
	return out, nil
}

// printApprovedExecutors is the action "scope" (D-173): it prints the providers this computer is approved for, so that the
// launcher starts the program with them. A computer the owner added a provider to in «My computer» thus runs it after its
// next start, without a new pairing. A failure prints nothing to stdout and returns 1: the launcher then keeps the set it
// last knew, so a computer without a network still starts.
func printApprovedExecutors(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.LoadHostWorker()
	if err != nil || cfg.PersonalKeyRoot == "" || cfg.SharedKeyRoot != "" {
		say(stderr, "hostworker: this computer is not connected as a personal one.")
		return 1
	}
	signer, _, err := hostTransport(cfg)
	if err != nil {
		say(stderr, "hostworker: the key of this computer is not available.")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := readApprovedScope(ctx, machinehttp.NewClient(cfg.OrchURL, cfg.MachineHTTPTimeout, signer))
	if err != nil {
		say(stderr, "hostworker: the approved providers could not be read.")
		return 1
	}
	say(stdout, approvedExecutorsLine(out.Executors))
	return 0
}
