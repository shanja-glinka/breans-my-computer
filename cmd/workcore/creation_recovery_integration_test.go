//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func TestIntegrationWorkCreationReplayRestoresRegistrationSinksBeforePush(t *testing.T) {
	ctx := t.Context()
	store := openHeldStore(t)
	registerHeldWork(t, store, nil)
	w := heldWork()
	if err := store.SetFolder(ctx, w.ID, t.TempDir(), "read"); err != nil {
		t.Fatal(err)
	}
	begun, err := store.BeginCreation(ctx, w.ID, 1, w.ConfigRevision, true)
	if err != nil || !begun {
		t.Fatalf("direct creation memo: %v, %v", begun, err)
	}
	const container = "core-container"
	var registers, pushes atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/work:register"):
			var in workbridgev1.RegisterBody
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.WorkID != w.ID || in.ConfigRevision != w.ConfigRevision || in.CreationAttempt != 1 {
				t.Errorf("registration for another Work: %+v, %v", in, err)
				out.WriteHeader(http.StatusBadRequest)
				return
			}
			if registers.Add(1) == 1 {
				// Core commits the registration and sends an incomplete answer.
				_, _ = out.Write([]byte("{"))
				return
			}
			machinehttp.WriteJSON(out, http.StatusOK, workbridgev1.RegisterResponse{
				Header: wire.V1(), WorkID: w.ID, ConfigRevision: w.ConfigRevision, ContainerID: container,
				ServiceLimits:    &workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 19},
				CoreCapabilities: []string{workbridgev1.CapabilityWorkFilesOutV1},
			})
		case strings.Contains(r.URL.Path, "events"):
			var in workbridgev1.HostEventsRequest
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.WorkID != w.ID || registers.Load() == 0 {
				t.Errorf("wrong Work or premature projection: %+v, %v", in, err)
				out.WriteHeader(http.StatusBadRequest)
				return
			}
			var seq int64
			if len(in.Events) > 0 {
				seq = in.Events[len(in.Events)-1].Seq
				pushes.Add(1)
				st, err := store.Load(r.Context(), w.ID)
				got, found, lookupErr := store.WorkByContainer(r.Context(), container)
				if err != nil || lookupErr != nil || !found || got != w.ID || st.Work.Limits.CooperatorTurnsPerHour != 19 || !st.Work.FilesOut {
					t.Errorf("push before restoring registration sinks: Work=%q, found=%v, limits=%+v, files=%v, errors=%v/%v", got, found, st.Work.Limits, st.Work.FilesOut, err, lookupErr)
				}
			}
			machinehttp.WriteJSON(out, http.StatusOK, workbridgev1.EventsResponse{Header: wire.V1(), WorkID: w.ID, ConfirmedSeq: seq})
		default:
			out.WriteHeader(http.StatusNotFound)
		}
	}))
	defer peer.Close()
	core, err := coreExecutor(heldTestSigner{}, workCoreConfigForPeer(peer.URL), store)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.reg.Register(ctx, w); err == nil {
		t.Fatal("the first Core answer was lost")
	}
	push := workruntime.NewPushEvents(store, store, core.reg, core.proj).WithCreationReconciliation(store, clock.NewSystem())
	out, err := push.Execute(ctx, w.ID)
	memo, known, memoErr := store.CreationMemo(ctx, w.ID)
	if err != nil || out.Remote != nil || memoErr != nil || !known || memo.State != ports.CreationRegistered ||
		registers.Load() != 2 || pushes.Load() == 0 {
		t.Fatalf("recovery: outcome=%+v error=%v memo=%+v memoErr=%v registers=%d pushes=%d", out, err, memo, memoErr, registers.Load(), pushes.Load())
	}
}

type heldTestSigner struct{}

func (heldTestSigner) Sign(*http.Request, string) error { return nil }

func workCoreConfigForPeer(url string) config.WorkCoreConfig {
	return config.WorkCoreConfig{OrchURL: url, HostID: "host-1", BridgeTimeout: time.Second}
}
