package main

import (
	"os"
	"os/user"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workruntime"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

// protectedHomeDirs are the directories inside the home directory that no work folder may equal, contain or lie in
// (IMPL-067 B4 N5): the directories of the CLIs and of the credentials, the keys, and the system library. The default
// data directory of the work core, ~/.breans, is among them.
func protectedHomeDirs() []string {
	return []string{".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config", ".claude", ".codex", ".breans", "Library"}
}

// homeDir returns the home directory of the user this process runs as, from the account database and not from the
// environment: the rule "only platform/config reads the environment" holds, and a missing or forged HOME cannot move
// the protected directories. It returns "" when the account has no usable home directory.
func homeDir() string {
	u, err := user.Current()
	if err != nil || u.HomeDir == "" || !filepath.IsAbs(u.HomeDir) {
		return ""
	}
	return filepath.Clean(u.HomeDir)
}

// lookupHome finds the home directory for the folder policy. Tests replace it with the fake home of their rig.
var lookupHome = homeDir //nolint:gochecknoglobals // Test seam of the command: the tests fake the home directory.

// lookupSystemRoots returns the system directories of the folder policy: the list the host checks too. Tests replace
// it, because their folders lie under the temporary directory of the machine.
var lookupSystemRoots = orch.SystemDirectories //nolint:gochecknoglobals // Test seam of the command: the tests place folders under the system temporary directory.

// folderPolicy returns the policy of the work folder check for this user: the home directory, the protected
// directories under it, the system directories (the host's list), the data directory of the work core and the key root of the host, and the uid of the process.
// When the home directory is unknown the policy refuses every folder (FolderPolicy.HomeUnknown): the rules that
// protect the home directory cannot be applied, so the folder modes read and write stay off while a work without a
// folder keeps working. A work core of the installed program also protects the home directory of that program
// (programHomeOf), wherever the owner installed it.
func folderPolicy(cfg config.WorkCoreConfig) workruntime.FolderPolicy {
	pol := policyFor(lookupHome(), cfg, os.Getuid())
	if program := programHomeOf(os.Executable); program != "" {
		pol.Protected = append(pol.Protected, program)
	}
	return pol
}

// programHomeOf returns the real home directory of the installed «Мой компьютер» program when this work core runs from
// one of its version directories (<home>/versions/<label>-<serial>/workcore, IMPL-067 B5c), or "". No work folder may
// equal, contain or lie in that home (Sol r2 Assignment): a turn that could write there could replace the programs the host runs,
// this work core among them. The host refuses the same directory again before every turn.
func programHomeOf(executable func() (string, error)) string {
	exe, err := executable()
	if err != nil {
		return ""
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return ""
	}
	versions := filepath.Dir(filepath.Dir(exe))
	if filepath.Base(versions) != "versions" {
		return ""
	}
	return filepath.Dir(versions)
}

// policyFor builds the policy for a known home directory, or the closed one for an empty home.
func policyFor(home string, cfg config.WorkCoreConfig, uid int) workruntime.FolderPolicy {
	pol := workruntime.FolderPolicy{UID: uid, SystemRoots: lookupSystemRoots()}
	if home == "" {
		pol.HomeUnknown = true
	} else {
		pol.Home = home
		for _, d := range protectedHomeDirs() {
			pol.Protected = append(pol.Protected, filepath.Join(home, d))
		}
	}
	for _, dir := range []string{cfg.DataDir, cfg.PersonalKeyRoot} {
		if dir != "" {
			pol.Protected = append(pol.Protected, dir)
		}
	}
	return pol
}
