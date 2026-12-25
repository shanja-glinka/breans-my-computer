package config

import "os"

// GraphicalSessionEnvironment returns the variables of the graphical session of a Linux computer that are set, as
// "NAME=value", for the sign-in window of the meetings (IMPL-117). macOS needs none.
//
// The variables are read with os.LookupEnv instead of an env tag, as LoadWorkCoreAssistant does: they belong to the desktop of
// the owner's machine, which the scanner of the server environment does not describe.
func GraphicalSessionEnvironment() []string {
	var out []string
	for _, name := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS"} {
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}
	return out
}
