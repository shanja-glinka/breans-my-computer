package config

import "os"

// GitEnvironment returns the environment the work core gives to the git program it runs for a box (IMPL-071 step P4): PATH to find
// git and its helpers, HOME and LANG for its configuration and its language, and GIT_TERMINAL_PROMPT=0, which turns every credential
// prompt into a failure. Nothing else of the process environment passes, so a variable of the owner cannot change what git does. A
// variable that is not set is left out.
func GitEnvironment() []string {
	out := []string{"GIT_TERMINAL_PROMPT=0"}
	for _, name := range []string{"PATH", "HOME", "LANG"} {
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}
	return out
}
