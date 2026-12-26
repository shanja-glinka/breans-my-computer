package gitbox

import (
	"context"
	"errors"
	"slices"
)

// errCopyCommand reports a command [Git.InCopy] does not run.
var errCopyCommand = errors.New("gitbox: not a command for the copy of a project")

// InCopy runs one git command in the copy of a project for what the computer does by itself around the runs of the project: it lists,
// compares and puts back files, and reads what an attempt left. The copy is written by agents and by the code of the project, so nothing they can name there is
// started: no hook, no monitor, no program of a submodule. The configuration of the person is not read: a filter it names, such as the
// one of git-lfs, does not exist here. A command that reads the content of files is refused while the repository itself names a
// filter (projectConfig), because git would start it.
func (g *Git) InCopy(ctx context.Context, dir string, args ...string) (string, error) {
	env := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	switch {
	case len(args) == 0:
		return "", errCopyCommand
	case slices.Contains([]string{"ls-files", "rev-parse", "init"}, args[0]):
	case slices.Contains([]string{"status", "checkout-index", "diff", "log"}, args[0]):
		if err := g.projectConfigWithEnv(ctx, dir, env); err != nil {
			return "", err
		}
		if args[0] == "diff" || args[0] == "log" {
			args = slices.Insert(slices.Clone(args), 1, "--no-ext-diff", "--no-textconv")
		}
	default:
		return "", errCopyCommand
	}
	return g.runProjectWithEnv(ctx, dir, env, append([]string{"-c", "log.showSignature=false", "--no-optional-locks"}, args...)...)
}
