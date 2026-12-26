package workruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type workImageStore struct {
	workstate.Store
	workstate.RoleToolStore
	workstate.SkillStore
	state   work.State
	session workstate.SkillSession
	claimed map[string]string
}

func (s *workImageStore) Apply(_ context.Context, _, command, digest string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	if old, exists := s.claimed[command]; exists {
		if old != digest {
			return workstate.Receipt{}, s.state, workstate.ErrFingerprintMismatch
		}
		return workstate.Receipt{Applied: true, Replayed: true}, s.state, nil
	}
	next, _, _, err := fn(s.state)
	if err != nil {
		return workstate.Receipt{}, s.state, err
	}
	s.claimed[command] = digest
	s.state = next
	return workstate.Receipt{Applied: true}, next, nil
}

func (s *workImageStore) ApplySkillCall(_ context.Context, _, _, _, _ string, fn workstate.SkillTransition) (workstate.Receipt, work.State, json.RawMessage, error) {
	next, _, _, session, response, err := fn(s.state, s.session)
	if err == nil {
		s.state, s.session = next, session
	}
	return workstate.Receipt{Applied: err == nil}, next, response, err
}

func (s *workImageStore) ReadSkillSession(context.Context, string, string) (work.State, workstate.SkillSession, error) {
	return s.state, s.session, nil
}

func (s *workImageStore) Receipt(_ context.Context, _, command string) (workstate.Receipt, bool, error) {
	digest, exists := s.claimed[command]
	return workstate.Receipt{Applied: exists, Fingerprint: digest}, exists, nil
}

func (*workImageStore) RecordToolCall(context.Context, string, string, string, string, string, string, int64) error {
	return nil
}

type imageToolUnusedExecutor struct{ ToolExecutor }

type workImageAudience string

func (a workImageAudience) ExchangeAudience(_ context.Context, ids ...string) ([]workbridgev1.ExchangeAudience, error) {
	return []workbridgev1.ExchangeAudience{{WorkID: ids[0], Outcome: string(a)}}, nil
}

type workImageProvider struct {
	calls []string
	jpeg  []byte
	after func()
}

func (p *workImageProvider) Generate(_ context.Context, prompt string, _ int) ([]byte, error) {
	p.calls = append(p.calls, prompt)
	if p.after != nil {
		p.after()
	}
	return p.jpeg, nil
}

func TestWorkImageRoleToolStagesOnlyAnAuthorizedRealImage(t *testing.T) {
	t.Parallel()
	const prompt = "Сгенерируй мне котика!"
	for _, tt := range []struct {
		name        string
		shared      bool
		badPrompt   bool
		revoked     bool
		noFiles     bool
		withholdKey bool
		native      bool
	}{
		{name: "owner reply"},
		{name: "wrong audience", shared: true},
		{name: "wrong prompt", badPrompt: true},
		{name: "attempt stopped during generation", revoked: true},
		{name: "files disallowed", noFiles: true},
		{name: "provider unavailable", withholdKey: true},
		{name: "native image in private Work without an API key", native: true},
		{name: "native image in shared Work without an API key", shared: true, native: true},
		{name: "native image withheld after Work cancellation", native: true, revoked: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			binding := workskillv1.Binding{
				Ref:           workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"},
				HostAttemptID: "host-attempt", HostFence: "fence", HostGeneration: 1,
			}
			state := telegramWriteState()
			state.Work.FilesOut, state.Work.RepresentativeID, state.Work.ConfigRevision = !tt.noFiles, "agent", "v1"
			state.Items[0].State, state.Items[0].Generation, state.Items[0].AssigneeID = work.ItemRunning, 1, "agent"
			state.Messages[0].Text = prompt
			state.Attempts = []work.Attempt{{
				ItemID: state.Items[0].ID, ExecutionRequestID: binding.Ref.ExecutionRequestID,
				ParticipantID: "agent", Generation: 1, Snapshot: work.Snapshot{Schema: true, ConfigRevision: "v1", Role: "representative"},
			}}
			s := &workImageStore{
				state: state, claimed: map[string]string{},
				session: workstate.SkillSession{Data: mustJSON(skillMetadata{Native: true, Binding: binding})},
			}
			var data bytes.Buffer
			if err := jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 12, 12)), nil); err != nil {
				t.Fatal(err)
			}
			provider := &workImageProvider{jpeg: data.Bytes()}
			if tt.revoked {
				provider.after = func() { s.state.Attempts[0].Outcome = work.OutcomeCancelled }
			}
			uc := NewRoleToolCalls(s, s, nil, imageToolUnusedExecutor{}, fixedClock{}, "").WithWorkAudience(telegramWriteAudience{personal: !tt.shared})
			if tt.shared {
				uc.WithWorkAudience(workImageAudience(workbridgev1.ExchangeAudienceNotPersonal))
			}
			if !tt.withholdKey && !tt.native {
				uc.WithImages(provider)
			}
			args := map[string]string{"prompt": prompt}
			if tt.badPrompt {
				args["prompt"] = "unrelated private context"
			}
			dir := filepath.Join(t.TempDir(), "private-session")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			call := workskillv1.ToolCall{Name: workskillv1.GenerateImageTool, Arguments: args, TurnDir: dir}
			if tt.native {
				completion := call
				completion.NativeImageStage, completion.GeneratedImage = workskillv1.NativeImageComplete, data.Bytes()
				out, err := uc.Call(t.Context(), binding, completion)
				if err != nil || out.Status != workskillv1.StatusRefused {
					t.Fatalf("native completion without its reservation passed: %+v %v", out, err)
				}
				call.NativeImageStage = workskillv1.NativeImageReserve
				out, err = uc.Call(t.Context(), binding, call)
				if err != nil || !out.NativeImageGranted {
					t.Fatalf("native image was not reserved: %+v %v", out, err)
				}
				if out, err = uc.Call(t.Context(), binding, call); err != nil || out.NativeImageGranted || out.Status != workskillv1.StatusRefused {
					t.Fatalf("Work permitted a second provider call: %+v %v", out, err)
				}
				if tt.revoked {
					s.state.Attempts[0].Outcome = work.OutcomeCancelled
				}
				call = completion
			}
			result, err := uc.Call(t.Context(), binding, call)
			if err != nil {
				t.Fatal(err)
			}
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tt.shared && !tt.native || tt.badPrompt || tt.revoked || tt.noFiles || tt.withholdKey {
				wantCalls := 0
				if tt.revoked && !tt.native {
					wantCalls = 1
				}
				if result.Status != workskillv1.StatusRefused || len(files) != 0 || len(provider.calls) != wantCalls {
					t.Fatalf("refused Work image was staged or billed incorrectly: %+v, %d files, %d calls", result, len(files), len(provider.calls))
				}
				return
			}
			if result.Status != workskillv1.StatusApplied || len(files) != 1 ||
				tt.native && len(provider.calls) != 0 || !tt.native && (len(provider.calls) != 1 || provider.calls[0] != prompt) {
				t.Fatalf("Work image was not generated from the exact prompt: %+v", result)
			}
			name := files[0].Name()
			content, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !bytes.Equal(content, data.Bytes()) || !bytes.Contains(result.Data, []byte(name)) ||
				strings.Contains(string(result.Data), dir) {
				t.Fatalf("Work result did not name the image as a relative file: %+v %v", result, err)
			}
			if tt.native {
				replay, err := uc.Call(t.Context(), binding, call)
				if err != nil || replay.Status != workskillv1.StatusApplied || !bytes.Equal(replay.Data, result.Data) {
					t.Fatalf("replayed delivery did not confirm the same staged image: %+v %v", replay, err)
				}
			} else {
				replay, err := uc.Call(t.Context(), binding, call)
				if err != nil || replay.Status != workskillv1.StatusRefused || len(provider.calls) != 1 {
					t.Fatalf("the same source authorized a second Work generation: %+v %v", replay, err)
				}
			}
		})
	}
}

func TestRoleImageDiscoveryUsesCurrentForeignConsent(t *testing.T) {
	rig := newTelegramGateRig(t)
	tool := workrole.Tool{Name: "image", ImageOutputVersion: workrole.ToolImageOutputVersionPNGBase64V1}
	if err := rig.tools.ReplaceRoleTools(t.Context(), "work", map[string][]workrole.Tool{"assistant": {tool}}, workstate.RoleToolKey{RoleKey: "assistant", Name: tool.Name}); err != nil {
		t.Fatal(err)
	}
	rig.tools.owners["work"] = "owner"
	var decision string
	consent := commandConsentFunc(func(workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
		if decision == "offline" {
			return workbridgev1.RoleCommandResponse{}, errors.New("offline")
		}
		return workbridgev1.RoleCommandResponse{Foreign: true, Decision: decision}, nil
	})
	checks := NewResultChecks(rig.tools, nil, nil, nil, "").WithRoleCommandConsent(consent)
	skills := NewSkills(rig.store).WithRoleTools(rig.tools).WithResultChecks(checks)
	for _, decision = range []string{workbridgev1.RoleCommandPending, workbridgev1.RoleCommandAllowed, workbridgev1.RoleCommandRefused, "offline"} {
		images, err := skills.roleImageOutput(t.Context(), telegramGateBinding())
		if err != nil || images != (decision == workbridgev1.RoleCommandAllowed) {
			t.Fatalf("decision %q: image discovery = %t, %v", decision, images, err)
		}
	}
}
