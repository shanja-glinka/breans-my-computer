//go:build stand

package main

import (
	"context"
	"os"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"
)

// standDevicesVariable is set to "approve" by the development stand alone.
const standDevicesVariable = "BREANS_STAND_DEVICES"

// standDeviceDialog answers for the person on the local stand, which has nobody at its computer: a device that asks is approved without a
// window. Its signature is still asked for and checked. Only a build with the tag "stand" holds this file.
func standDeviceDialog() devicetrust.Dialog {
	if os.Getenv(standDevicesVariable) != "approve" {
		return nil
	}
	return standDialog{}
}

type standDialog struct{}

// Ask implements [devicetrust.Dialog].
func (standDialog) Ask(context.Context, string, string) (bool, error) { return true, nil }
