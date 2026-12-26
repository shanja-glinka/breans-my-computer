package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
)

// Delivery is optional. A missing notification service must never revoke the machine's scope.
func pollSignIns(ctx context.Context, client *machinehttp.Client, state string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out personalv1.SignInNotices
	if err := client.Post(ctx, personalv1.SignInNoticesPath, hostv1.RouteClass, wire.V1(), &out); err != nil || wire.CheckVersion(out.ContractVersion()) != nil {
		return
	}
	notifySignIns(ctx, filepath.Join(state, "sign-ins.seen"), out.Items, ownerdesk.Notify)
}

func notifySignIns(ctx context.Context, path string, items []personalv1.SignInNotice, notify func(context.Context, string) error) {
	if len(items) == 0 || len(items) > 20 {
		return
	}
	var seen, ids []string
	if raw, err := os.ReadFile(path); err == nil { //nolint:gosec // fixed file under the local state directory
		_ = json.Unmarshal(raw, &seen)
	}
	var fresh []personalv1.SignInNotice
	for _, item := range items {
		if item.ID == "" || slices.Contains(ids, item.ID) {
			continue
		}
		ids = append(ids, item.ID)
		if !slices.Contains(seen, item.ID) {
			fresh = append(fresh, item)
		}
	}
	if len(fresh) == 0 {
		return
	}
	n := fresh[0]
	text := fmt.Sprintf("Новый вход в Breans · %s · %.60s", n.At.Local().Format("02.01 15:04"), n.Device)
	if len(fresh) > 1 {
		text = fmt.Sprintf("Новых входов в Breans — %d. Последний · %s · %.60s", len(fresh), n.At.Local().Format("02.01 15:04"), n.Device)
	}
	clean, err := ownerdesk.NoticeText(text)
	if err != nil || notify(ctx, clean) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".seen-*")
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(ids)
	if closeErr := f.Close(); err == nil && closeErr == nil {
		_ = os.Rename(f.Name(), path)
	}
}
