//go:build !stand

package main

import "github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"

// standDeviceDialog is absent from every released program: a device is approved by the person at the computer alone.
func standDeviceDialog() devicetrust.Dialog { return nil }
