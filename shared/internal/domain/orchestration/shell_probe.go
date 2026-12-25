package orchestration

import "fmt"

// ShellProbeExpect is what the probe knows before it runs: the id the shell must carry, its folder and its home.
type ShellProbeExpect struct{ ID, Folder, Home string }

// shellProbeWant is what each check of the terminal must show. tty is the PTY, cwd the folder of the work, home the account's home,
// mark the id the shell carries, secret_env the count of the program's planted secrets in the shell's environment, write_folder the
// write of a file into the folder (a real terminal writes it); the job-control lines are what the keystrokes must produce (Ctrl+C
// returns the prompt, Ctrl+Z stops the job, fg resumes it and Ctrl+C ends it).
func shellProbeWant(e ShellProbeExpect) map[string]string {
	return map[string]string{
		"tty":           "yes",
		"cwd":           e.Folder,
		"home":          e.Home,
		"mark":          e.ID,
		"secret_env":    "0",
		"write_folder":  "allowed",
		"ctrlc":         "returned",
		"ctrlz_stopped": "T",
		"fg_finished":   "0",
	}
}

// ShellProbeChecks are the names of the checks of the terminal probe, in the order they print.
func ShellProbeChecks() []string {
	return []string{"tty", "cwd", "home", "mark", "secret_env", "write_folder", "ctrlc", "ctrlz_stopped", "fg_finished"}
}

// EvaluateShellProbe returns the failures of a result against what the terminal must do: a check that is missing is a failure,
// because a line the shell never printed proves nothing.
func EvaluateShellProbe(verdicts map[string]string, e ShellProbeExpect) []string {
	want := shellProbeWant(e)
	var failures []string
	for _, name := range ShellProbeChecks() {
		got, ok := verdicts[name]
		switch {
		case !ok:
			failures = append(failures, name+": no verdict")
		case got != want[name]:
			failures = append(failures, fmt.Sprintf("%s: got %q, want %q", name, got, want[name]))
		}
	}
	return failures
}
