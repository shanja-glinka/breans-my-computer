package main

import (
	"context"
	"io"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
)

// resetPersonalPasscode signs a single reset with this computer's enrolled key.
// A static or shared worker cannot use this action; failures never print keys or server details.
func resetPersonalPasscode(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.LoadHostWorker()
	if err != nil || cfg.PersonalKeyRoot == "" || cfg.SharedKeyRoot != "" {
		say(stderr, "Не удалось сбросить код-пароль: компьютер не подключён как личный.")
		return 1
	}
	signer, _, err := hostTransport(cfg)
	if err != nil {
		say(stderr, "Не удалось сбросить код-пароль: ключ компьютера недоступен.")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out struct {
		wire.Header
		Completed bool `json:"completed"`
	}
	err = machinehttp.NewClient(cfg.OrchURL, cfg.MachineHTTPTimeout, signer).Post(ctx, wire.MachinePathPrefix+"personal/passcode-reset", hostv1.RouteClass, wire.V1(), &out)
	if err != nil || wire.CheckVersion(out.ContractVersion()) != nil || !out.Completed {
		say(stderr, "Не удалось сбросить код-пароль. Проверьте подключение компьютера и повторите команду.")
		return 1
	}
	say(stdout, "Код-пароль сброшен. Создайте новый код на сайте; все приватные сессии закрыты.")
	return 0
}
