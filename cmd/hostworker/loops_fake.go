package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// fakeLoopOn reports whether this host is the platform's stand-in host, which serves the live conversations with the fake model
// (IMPL-120). A real host and the stand-in personal computer keep the rules of [systemLoopOn] and [newAssistantLoops].
func fakeLoopOn(cfg config.HostWorkerConfig) bool {
	return cfg.Fake && cfg.PersonalKeyRoot == ""
}

// newFakeAssistantLoops builds the live conversations of the stand-in host the way a system host has them: one server per session, every
// input protected, no tool of a personal computer. Only the model is replaced: its server lives in this process. The executors are
// replaced by copies that announce a version known to serve a live conversation.
func newFakeAssistantLoops(executors map[string]ports.CLIExecutor, root string, link ports.LoopLink, fetcher ports.AttachmentFetcher, report func(context.Context, string, ports.HostCommandUpdate) error, log *slog.Logger) *hostworker.AssistantLoops {
	cfg := hostworker.AssistantLoopsConfig{
		ServerPerSession: true, ServerIdle: systemServerIdle, ProtectedIdle: systemProtectedIdle, System: true,
		Backends: map[string]hostworker.AssistantBackend{},
		Link:     link, Fetcher: fetcher, Report: report, Check: richcheckmcp.Remarks, Root: root, Log: log,
	}
	for name, executor := range executors {
		fake, ok := executor.(*fakecli.Executor)
		if !ok {
			continue
		}
		fake = fake.WithAssistant(fakeLiveVersion(name))
		executors[name] = fake
		cfg.Backends[name] = hostworker.AssistantBackend{Launcher: fake, SessionServer: func(_ context.Context, principal, _ string) (ports.AgentServerSpec, func() error, error) {
			if principal == "" {
				return ports.AgentServerSpec{}, nil, errors.New("fake assistant server needs a principal")
			}
			return ports.AgentServerSpec{Principal: principal, RequireTurnAcknowledgment: true}, func() error { return nil }, nil
		}}
	}
	backends := cfg.Backends
	cfg.WriteFence = func(name string) bool { return backends[name].Launcher != nil }
	return hostworker.NewAssistantLoops(cfg)
}

// fakeLiveVersion is the version the stand-in announces for an executor: the newest one the release was checked with.
func fakeLiveVersion(executor string) string {
	switch executor {
	case wire.KeyProviderGemini:
		return clisupport.GeminiSDK
	case wire.KeyProviderDeepSeek:
		return clisupport.DeepSeekSDK
	}
	return clisupport.Install(executor)
}
