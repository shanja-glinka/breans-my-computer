package workruntime

import (
	"context"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// WithExchangeAudience wires the current D-148 audience for the participant's on-demand project address lookup.
func (uc *Skills) WithExchangeAudience(a ExchangeAudience) *Skills {
	uc.audience = a
	return uc
}

func projectPathPeerRead(state work.State, response workskillv1.Response, actor string, in workskillv1.ReadArgs) workskillv1.Response {
	switch {
	case in.ItemID == "" || in.SourceKind != "" || in.SourceID != "" || in.Version != "" || in.Cursor != "" || in.MaxBytes != 0:
		response = responseRefusal(response, "invalid_request", "project_path_peers accepts only item_id and request_id", "item_id", "", nil)
	case actor != state.Cooperator() || !state.Work.Coop || !state.Work.Handoff || !state.Work.Exchange:
		response = responseRefusal(response, "exchange_unavailable", "the current turn cannot look up an exchange address", "", "", nil)
	}
	return response
}

func (uc *Skills) projectPathPeerResponse(ctx context.Context, binding workskillv1.Binding, itemID string, response workskillv1.Response) (workskillv1.Response, error) {
	type pathPeers interface {
		ProjectPathPeers(context.Context, string, []string, int) ([]string, error)
	}
	reader, reads := uc.store.(workstate.SkillSessionReader)
	peers, lists := uc.store.(pathPeers)
	addresses := []string{}
	if reads && lists && uc.audience != nil {
		paths, err := projectPeerQueryScope(ctx, reader, binding, itemID)
		if err != nil {
			return workskillv1.Response{}, err
		}
		if len(paths) > 0 {
			const candidateLimit = 4
			candidates, err := peers.ProjectPathPeers(ctx, binding.Ref.WorkID, paths, candidateLimit)
			if err != nil {
				return workskillv1.Response{}, err
			}
			for _, target := range candidates {
				ids := []string{binding.Ref.WorkID, target}
				out, err := uc.audience.ExchangeAudience(ctx, ids...)
				if err != nil || len(out) != len(ids) {
					continue
				}
				if out[0].WorkID != ids[0] || out[0].Outcome != workbridgev1.ExchangeAudienceAllowed {
					break
				}
				if out[1].WorkID == target && out[1].Outcome == workbridgev1.ExchangeAudienceAllowed {
					addresses = append(addresses, target)
				}
			}
			current, err := projectPeerQueryScope(ctx, reader, binding, itemID)
			if err != nil {
				return workskillv1.Response{}, err
			}
			if !slices.Equal(paths, current) {
				addresses = []string{}
			}
		}
	}
	response.Data = mustJSON(struct {
		WorkIDs []string `json:"work_ids"`
	}{addresses})
	return response, nil
}

func projectPeerQueryScope(ctx context.Context, store workstate.SkillSessionReader, binding workskillv1.Binding, itemID string) ([]string, error) {
	state, session, err := store.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return nil, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return nil, err
	}
	if !meta.Native || meta.Closed || meta.Binding != binding || !state.Work.Coop || !state.Work.Handoff || !state.Work.Exchange {
		return nil, nil
	}
	if _, actor, err := validateNativeAttempt(state, binding, false); err != nil || actor != state.Cooperator() {
		return nil, nil
	}
	return state.ProjectWaitingPaths(itemID), nil
}
