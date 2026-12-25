package config

import "os"

// DesktopEnvironment supplies only user process essentials to desktop commands, never service credentials or
// inherited GUI variables. The wrapper discovers the active graphical session again on every invocation.
func DesktopEnvironment() []string {
	var out []string
	for _, key := range []string{"PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL"} {
		if value, ok := os.LookupEnv(key); ok {
			out = append(out, key+"="+value)
		}
	}
	return out
}
