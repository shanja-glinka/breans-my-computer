package hostworker

import (
	"context"
	"errors"
	"path/filepath"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func (m *WorkSessions) startComputerShell(ctx context.Context, args ws1.ShellStartArgs) string {
	if !m.computerAllowed() || !filepath.IsAbs(m.cfg.ComputerHome) || !orch.ValidWorkKey(args.Key) || args.SessionID == "" || args.WorkID != "" || args.ContainerID != "" || args.FolderGeneration != 0 {
		return "invalid_args"
	}
	if reason := m.consent(args.ConversationID); reason != "" {
		return reason
	}
	sup := m.cfg.Shells
	if sup == nil || sup.Launcher == nil || sup.Verified == nil || !sup.Verified(ctx) {
		return reasonShellCapability
	}
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	defer m.beginKey(args.Key)()
	live, err := m.listLive(ctx)
	if err != nil {
		return reasonShellStart
	}
	for _, s := range live {
		if s.Key == args.Key && s.Alive {
			return ""
		}
	}
	// Asked again under the lock: an access taken away meanwhile opens no pane.
	if reason := m.consent(args.ConversationID); reason != "" {
		return reason
	}
	argv, err := sup.Launcher.ShellArgv(args.SessionID)
	if err != nil {
		return reasonShellCapability
	}
	state := shellState{Kind: ws1.KindComputer, ConversationID: args.ConversationID, Key: args.Key, SessionID: args.SessionID}
	if err := m.writeShellState(state); err != nil {
		return reasonShellStart
	}
	if err := m.cfg.Runtime.Start(ctx, ports.WorkSessionSpec{Key: args.Key, Dir: m.cfg.ComputerHome, Argv: argv, Cols: m.cfg.Cols, Rows: m.cfg.Rows}); err != nil && !errors.Is(err, ports.ErrWorkSessionExists) {
		m.dropShellState(args.Key)
		return reasonShellStart
	}
	m.mu.Lock()
	m.shells[args.Key] = state
	m.mu.Unlock()
	return ""
}
