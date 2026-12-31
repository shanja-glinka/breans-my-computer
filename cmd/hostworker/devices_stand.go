//go:build stand

package main

import (
	"context"
	"errors"
	"os"
	"sync/atomic"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"
)

// standDevicesVariable is set by the development stand alone: "approve" answers for every device, "first" for the first one only.
const standDevicesVariable = "BREANS_STAND_DEVICES"

// standDeviceDialog answers for the person on the local stand, which has nobody at its computer: a device that asks is approved without a
// window. Its signature is still asked for and checked. Only a build with the tag "stand" holds this file.
func standDeviceDialog() devicetrust.Dialog {
	switch os.Getenv(standDevicesVariable) {
	case "approve":
		return standDialog{}
	case "first":
		return &standFirst{}
	}
	return nil
}

type standDialog struct{}

// Ask implements [devicetrust.Dialog].
func (standDialog) Ask(context.Context, string, string) (bool, error) { return true, nil }

// standFirst approves one device, and then nobody is at the computer: the next ones wait for the answer of an approved device (D-279).
type standFirst struct{ answered atomic.Bool }

// Ask implements [devicetrust.Dialog].
func (d *standFirst) Ask(context.Context, string, string) (bool, error) {
	if d.answered.Swap(true) {
		return false, errors.New("nobody is at the computer of the stand")
	}
	return true, nil
}
