package wordstat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

const (
	// Failure marks a safe refusal returned through the isolated output channel.
	Failure = "Wordstat request failed. "
	// EnvGuard identifies a preflighted call in the isolated process.
	EnvGuard = "WORKCORE_DEMAND_GUARD"
	// Guarded is an internal marker, never a credential or proof of consent.
	Guarded = "wordstat-v1"
)

type history interface {
	TakeDemand(context.Context, string) error
}

const workPrefix = "work:"

// WorkRequest keeps a Work execution separate from a personal chat request.
func WorkRequest(executionID string) string {
	if executionID == "" {
		return ""
	}
	return workPrefix + executionID
}

// Admit checks access on the trusted side of the sandbox. The isolated
// child has neither the owner's read history nor a writable quota file.
func Admit(ctx context.Context, desk history, request string, privateWork bool, argv []string, values map[string]string, addresses []string, now time.Time) error {
	if len(argv) < 3 || argv[0] != "workcore" || argv[1] != "demand" || request == "" || request == workPrefix ||
		strings.HasPrefix(request, workPrefix) != privateWork {
		return errors.New("use an authorized personal request or private Work for Wordstat")
	}
	if _, err := Parse(argv[2:], now); err != nil {
		return err
	}
	if values[clisupport.DemandKey] == "" || len(values) > 2 || len(values) == 2 && values[clisupport.DemandFolder] == "" {
		return errors.New("check the Wordstat registry selection or provide a table")
	}
	if !slices.Contains(addresses, Host) && !slices.Equal(addresses, []string{"*"}) {
		return errors.New("allow " + Host + " for each selected registry entry")
	}
	return desk.TakeDemand(ctx, request)
}
