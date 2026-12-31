package main

import (
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/devicedialog"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

// deviceBook is the list of devices the owner approved on this computer (IMPL-125, D-227 item 5).
func deviceBook(state, hostID string, logger *slog.Logger) *devicetrust.Book {
	var dialog devicetrust.Dialog = devicedialog.New()
	if stand := standDeviceDialog(); stand != nil {
		dialog = stand
	}
	return devicetrust.New(devicetrust.Config{Dir: state, HostID: hostID, Dialog: dialog, Now: time.Now, Log: logger})
}

const devicesUsage = "Использование: breans devices | breans devices allow КОД | breans devices forget КОД\nUsage: breans devices | breans devices allow CODE | breans devices forget CODE"

// devicesAction serves breans devices: only a person at the computer runs it, and the running program reads the same list.
func devicesAction(args []string, stateRoot string, stdout, stderr io.Writer) int {
	cfg, err := config.LoadHostWorker()
	if err != nil || cfg.PersonalKeyRoot == "" || cfg.HostID == "" {
		say(stderr, "Компьютер не подключён. The computer is not connected.")
		return 1
	}
	if stateRoot == "" {
		stateRoot = cfg.StateRoot
	}
	state, err := filepath.Abs(stateRoot)
	if err != nil {
		say(stderr, err)
		return 1
	}
	return devicesCommand(devicetrust.New(devicetrust.Config{Dir: state, HostID: cfg.HostID}), args, stdout, stderr)
}

func devicesCommand(book *devicetrust.Book, args []string, stdout, stderr io.Writer) int {
	failed := func(err error) int {
		say(stderr, "Список устройств недоступен. The list of devices is unavailable:", err)
		return 1
	}
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		approved, waiting, err := book.Devices()
		if err != nil {
			return failed(err)
		}
		if len(approved)+len(waiting) == 0 {
			say(stdout, "Устройств нет. No devices.")
		}
		for _, d := range approved {
			from := ""
			if d.ApprovedBy != "" {
				from = ", с / from " + approverName(approved, d.ApprovedBy)
			}
			sayf(stdout, "%s  %s  одобрено / approved %s%s\n", deviceCode(d.PublicKey), d.Name, d.ApprovedAt.Local().Format("2006-01-02 15:04"), from)
		}
		for _, r := range waiting {
			sayf(stdout, "%s  %s  ждёт / waiting: breans devices allow %s\n", deviceCode(r.PublicKey), r.Name, deviceCode(r.PublicKey))
		}
		return 0
	case len(args) == 2 && args[0] == "allow":
		d, err := book.AllowCode(args[1])
		if errors.Is(err, devicetrust.ErrNotFound) {
			say(stderr, "Устройство с таким кодом не ждёт одобрения. Нажмите «Одобрить это устройство» на нём ещё раз и сверьте код.")
			say(stderr, "No device with this code is waiting. Press “Approve this device” on it again and compare the code.")
			return 1
		}
		if err != nil {
			return failed(err)
		}
		sayf(stdout, "Одобрено: %s. Approved.\n", d.Name)
		return 0
	case len(args) == 2 && args[0] == "forget":
		approved, _, err := book.Devices()
		if err != nil {
			return failed(err)
		}
		for _, d := range approved {
			if !devicegrant.SameCode(args[1], deviceCode(d.PublicKey)) {
				continue
			}
			if err := book.Forget(d.ID); err != nil {
				return failed(err)
			}
			sayf(stdout, "Забыто: %s. Открытый с него доступ закрыт. Forgotten; its access is closed.\n", d.Name)
			return 0
		}
		say(stderr, "Одобренного устройства с таким кодом нет. No approved device has this code.")
		return 1
	}
	say(stderr, devicesUsage)
	return 2
}

// approverName names the approved device that answered for the person; it may be forgotten since.
func approverName(approved []devicetrust.Device, id string) string {
	for _, d := range approved {
		if d.ID == id {
			return d.Name
		}
	}
	return "другого устройства / another device"
}

func deviceCode(publicKey string) string {
	key, err := devicegrant.ParseKey(publicKey)
	if err != nil {
		return "?"
	}
	return key.Code()
}
