//go:build !linux && !darwin

package variablerun

import (
	"context"
	"net"
	"os/exec"
)

func guard(context.Context, string, string, string, bool) *exec.Cmd { return nil }
func enter(request) (func(), error)                                 { return nil, errGuard }
func fenced() bool                                                  { return false }
func sweep() bool                                                   { return false }
func listen(context.Context, string) (net.Listener, string, error)  { return nil, "", errGuard }
func prepare(context.Context, string, string) error                 { return errGuard }

func preventCoreDump() bool { return false }
