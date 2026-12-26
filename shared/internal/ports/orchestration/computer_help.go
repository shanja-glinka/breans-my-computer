package orchestration

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// HelperReads records the evidence of a single helper run without sending tool arguments to the server.
type HelperReads interface {
	File(path string)
	Command(command string)
	Foreign()
	Complete()
}

// HelperPages grants access to the private folder of a single helper run.
type HelperPages struct {
	Folder      string
	ReadForeign func()
}

// HelperPageKnowledge is added only when the program actually offers page_look.
const HelperPageKnowledge = "Проверяй страницу через page_look. В песочнице нельзя и не нужно запускать браузер самому. Для этого не вызывай computer_help."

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
		// StartComputerHelp serves one turn. lead also lets it ask for a request to the computer's agent ([personalv1.NeedTask]).
		StartComputerHelp(ctx context.Context, lead bool, pages *HelperPages, call func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error)) (ToolSession, error)
	}
)
