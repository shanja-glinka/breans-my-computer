package claudesession

import "path/filepath"

// ThreadDir is the directory where Claude Code, run with env in cwd, keeps the files of its sessions; "" when either is unknown.
func ThreadDir(env []string, cwd string) string {
	projects, err := (&server{env: env}).projectsDir()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	return filepath.Join(projects, escapeCwd(cwd))
}
