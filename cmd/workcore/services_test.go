package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/servicev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

func TestServiceReadSignsTheSameSelectionWhileWorking(t *testing.T) {
	body := workbridgev1.ServiceReadBody{WorkID: "work", ConfigRevision: "one", Key: "execution:one", Args: servicev1.Args{Op: "list", Words: "tea"}}
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req workbridgev1.HostServiceReadRequest
		if r.Method != http.MethodPost || r.URL.Path != fmt.Sprintf(workbridgev1.HostServiceReadPathFormat, "computer") ||
			r.Header.Get("X-Route") != hostv1.RouteClass || json.NewDecoder(r.Body).Decode(&req) != nil || !reflect.DeepEqual(req.ServiceReadBody, body) {
			t.Error("the signed selection changed")
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, servicev1.Response{Header: wire.V1(), Working: count.Add(1) == 1, Text: "done"})
	}))
	defer server.Close()
	client := serviceClient{client: machinehttp.NewClient(server.URL, time.Second, routeSigner{}), host: "computer"}
	got, err := client.ReadService(t.Context(), body)
	if err != nil || got.Working || got.Text != "done" || count.Load() != 2 {
		t.Fatalf("response: %+v, %v, %d requests", got, err, count.Load())
	}
}
