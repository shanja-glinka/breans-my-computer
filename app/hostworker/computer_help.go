package hostworker

import (
	"context"
	"strings"
	"sync"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// helpOnce keeps one signal per need per attempt/input even when the model retries or calls concurrently.
func helpOnce(link ports.ComputerHelpLink, proof personalv1.HelpHostRequest, lead bool) func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
	var mu sync.Mutex
	seen := map[string]personalv1.HelpRaiseResponse{}
	return func(ctx context.Context, call personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
		if !lead && (call.Need == personalv1.NeedRole || call.Need == personalv1.NeedSkill || call.Need == personalv1.NeedTask) {
			return personalv1.HelpRaiseResponse{Header: wire.V1(), Outcome: personalv1.HelpTaskLeadOnly}, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if out, ok := seen[call.Need]; ok {
			return out, nil
		}
		proof.Header, proof.Call = wire.V1(), call
		// An uncertain outcome is not permission to emit another signal from the same attempt/input.
		seen[call.Need] = personalv1.HelpRaiseResponse{Header: wire.V1(), Outcome: "refused"}
		out, err := link.ComputerHelp(ctx, proof)
		switch {
		case err == nil && out.Outcome == personalv1.HelpTaskText:
			delete(seen, call.Need) // nothing was shown to the owner: the words may be corrected in the same turn
		case err == nil:
			seen[call.Need] = out
		}
		return out, err
	}
}

// leadsWork reports the turn of the lead of a Work whose owner is alone in it, as Core admitted it.
func leadsWork(p ports.Payload) bool {
	return p.WorkAttempt != nil && p.WorkAttempt.Lead && p.WorkAttempt.Personal
}

func (w *Worker) computerHelp(ctx context.Context, a *attempt, turn *ports.Turn) (ports.ToolSession, error) {
	env := a.env
	if !orch.MaySignalComputerHelp(w.cfg.Personal, func() string {
		if env.SelectedRoute != nil {
			return env.SelectedRoute.CredentialOwnerID
		}
		return ""
	}(), func() string {
		if env.Authority != nil {
			return env.Authority.RequesterID
		}
		return ""
	}(), env.Payload.ComputerCooperator) {
		return nil, nil
	}
	factory, ok := w.cfg.ToolServers.(ports.ComputerHelpServerFactory)
	link, linked := w.link.(ports.ComputerHelpLink)
	if !ok || !linked {
		return nil, orch.ErrPersonalWorkerDenied
	}
	var pages *ports.HelperPages
	if parent := env.Payload.LoopParent; parent != nil && parent.Workspace && !env.Payload.ObserveOnly && a.helperFolder != nil && turn.HelperReads != nil && !turn.CrossPerson {
		pages = &ports.HelperPages{Folder: a.helperFolder.Folder, ReadForeign: turn.HelperReads.Foreign}
		turn.HelperPages = true
		turn.SystemPrompt += "\n" + ports.HelperPageKnowledge + " Для телефона начни с ширины 390 и проверь кнопку шагами click и expect.\n"
	}
	lead := leadsWork(env.Payload)
	server, err := factory.StartComputerHelp(ctx, lead, pages, helpOnce(link, personalv1.HelpHostRequest{AttemptID: env.AttemptID, Fence: env.Fence}, lead))
	if err != nil {
		return nil, err
	}
	turn.ComputerHelpAddress, turn.ComputerHelpToken = server.Address(), server.Token()
	if !strings.Contains(turn.SystemPrompt, orch.ComputerHelpKnowledge) {
		turn.SystemPrompt += orch.ComputerHelpKnowledge
	}
	return server, nil
}

func (m *WorkSessions) signalComputerHelp(ctx context.Context, key string, call personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
	if call.Need == personalv1.NeedRole || call.Need == personalv1.NeedSkill {
		return personalv1.HelpRaiseResponse{}, orch.ErrPersonalWorkerDenied
	}
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	if !m.cfg.OwnLogin {
		return personalv1.HelpRaiseResponse{}, orch.ErrPersonalWorkerDenied
	}
	var in *hostInput
	m.mu.Lock()
	for _, candidate := range m.inputs {
		if candidate.Args.Key == key && !terminalInput(candidate.Status) && candidate.Status != "queued" {
			in = candidate
			break
		}
	}
	m.mu.Unlock()
	if in == nil || in.Args.ToolScope == nil || in.Args.ActorRole == "system_signal" {
		return personalv1.HelpRaiseResponse{}, orch.ErrPersonalWorkerDenied
	}
	if _, err := m.currentWorkInput(ctx, key, producttools.Call{WorkTaskID: in.Args.CommandID, WorkScopeDigest: in.Args.ToolScope.Digest}); err != nil {
		return personalv1.HelpRaiseResponse{}, err
	}
	link, ok := m.cfg.ToolLink.(ports.ComputerHelpLink)
	if !ok {
		return personalv1.HelpRaiseResponse{}, orch.ErrPersonalWorkerDenied
	}
	if out, ok := in.HelpSignals[call.Need]; ok {
		return out, nil
	}
	raw, err := m.prepareWorkToolReceipt(in)
	if err != nil {
		return personalv1.HelpRaiseResponse{}, err
	}
	if err := m.sendWorkToolReceipt(ctx, in.CommandID, raw); err != nil {
		return personalv1.HelpRaiseResponse{}, err
	}
	if in.HelpSignals == nil {
		in.HelpSignals = map[string]personalv1.HelpRaiseResponse{}
	}
	in.HelpSignals[call.Need] = personalv1.HelpRaiseResponse{Header: wire.V1(), Outcome: "refused"}
	if err := m.persistInput(in); err != nil {
		return personalv1.HelpRaiseResponse{}, err
	}
	out, err := link.ComputerHelp(ctx, personalv1.HelpHostRequest{Header: wire.V1(), Call: call, InputID: in.Args.CommandID, SessionID: in.Args.SessionID, HostCommandID: in.CommandID})
	if err == nil {
		in.HelpSignals[call.Need] = out
		if err := m.persistInput(in); err != nil {
			return out, err
		}
	}
	return out, err
}
