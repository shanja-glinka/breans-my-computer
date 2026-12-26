package awake

// commands are the locks of logind: against sleep and idleness, and against idleness alone where the policy of the system does not let this
// user block sleep. The lock lives as long as cat, which ends with its input.
func commands(int) [][]string {
	lock := func(what string) []string {
		return []string{"systemd-inhibit", "--what=" + what, "--mode=block", "--who=Breans", "--why=An agent is working", "cat"}
	}
	return [][]string{lock("sleep:idle"), lock("idle")}
}
