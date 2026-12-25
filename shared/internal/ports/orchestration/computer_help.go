package orchestration

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// ComputerHelpGrant is live host authority; the source owner supplies all product identity.
type ComputerHelpGrant struct {
	OwnerID, HostID string
	Generation      int64
	Origin          string
	Resolve         personalv1.HelpResolveRequest
}

// ComputerHelpAuthority admits only live owner inputs/attempts on their credential-generation-fenced personal host.
type ComputerHelpAuthority interface {
	AuthorizeComputerHelp(context.Context, string, personalv1.HelpHostRequest) (ComputerHelpGrant, error)
	CurrentHostState(context.Context, string) (personalv1.HostState, error)
}

// ComputerHelpOrigin calls the signed source pair and then Messenger's durable request owner.
type ComputerHelpOrigin interface {
	ResolveComputerHelp(context.Context, ComputerHelpGrant) (personalv1.HelpSource, error)
	RaiseComputerHelp(context.Context, personalv1.HelpRaiseRequest) (personalv1.HelpRaiseResponse, error)
}

// ComputerHelpLink is the host-held authenticated signal transport.
type (
	ComputerHelpLink interface {
		ComputerHelp(context.Context, personalv1.HelpHostRequest) (personalv1.HelpRaiseResponse, error)
	}
	// ComputerHelpServerFactory starts a separate fixed-schema MCP server, outside product-read-v1.
	ComputerHelpServerFactory interface {
		StartComputerHelpAt(context.Context, string, string, func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ToolSession, error)
		StartComputerHelp(context.Context, func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ToolSession, error)
	}
)
