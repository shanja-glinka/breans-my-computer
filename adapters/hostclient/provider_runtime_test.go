package hostclient_test

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

func TestDispatchEnvelopePreservesEffectiveRuntimeAuthority(t *testing.T) {
	t.Parallel()
	want := wire.ProviderRuntime{PolicyVersion: 1, Executor: "codex", Model: models.TestAstra, Effort: "ultra", PersonalRuntimeAuthorized: true}
	env := hostclient.Envelope(hostv1.DispatchEnvelope{Authority: &wire.ProviderAuthority{Runtime: &want}})
	if env.Authority == nil || env.Authority.Runtime == nil || *env.Authority.Runtime != (orch.ProviderRuntime{
		PolicyVersion: want.PolicyVersion, Executor: want.Executor, Model: want.Model, Effort: want.Effort,
		PersonalRuntimeAuthorized: want.PersonalRuntimeAuthorized,
	}) {
		t.Fatalf("dispatch envelope lost Core runtime claim: %+v", env.Authority)
	}
}
