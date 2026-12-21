package roletoolexec

import (
	"encoding/base64"
	"fmt"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// desktopTrustedKeys carries the release's public trust file, in both hostworker and workcore.
//
//nolint:gochecknoglobals // set by ops/personal/build.sh with -X; ordinary builds leave it blank
var desktopTrustedKeys string

// bindManagedDesktop supplies the final argument only when both the fixed template and the expanded command
// match a shipped wrapper. An argument supplied to an ordinary role cannot opt it into this launch path.
func bindManagedDesktop(template, argv []string, size int) ([]string, error) {
	marked, accepted := clisupport.MatchManagedDesktopRole(template)
	actualMarked, actualAccepted := clisupport.MatchManagedDesktopRole(argv)
	if !marked && !actualMarked {
		return argv, nil
	}
	if !accepted || !actualAccepted {
		return nil, fmt.Errorf("%w: unknown managed desktop wrapper", ErrTemplate)
	}
	launcher, err := managedDesktopLauncher()
	if err != nil {
		return nil, err
	}
	last := len(argv) - 1
	if size-len(argv[last])+len(launcher) > MaxArgvBytes {
		return nil, fmt.Errorf("%w: the command is longer than %d bytes", ErrArgument, MaxArgvBytes)
	}
	argv[last] = launcher
	return argv, nil
}

func managedDesktopLauncher() (string, error) {
	exe, err := realSelfExecutable()
	if err != nil {
		return "", err
	}
	releaseDir := filepath.Dir(exe)
	versions := filepath.Dir(releaseDir)
	if !filepath.IsAbs(exe) || filepath.Base(versions) != "versions" {
		return "", fmt.Errorf("%w: managed desktop requires an installed release", ErrTemplate)
	}
	if base := filepath.Base(exe); base != "hostworker" && base != SelfProgram {
		return "", fmt.Errorf("%w: managed desktop requires the hostworker or workcore of the running release", ErrTemplate)
	}
	raw, err := base64.StdEncoding.DecodeString(desktopTrustedKeys)
	if err != nil {
		return "", fmt.Errorf("%w: invalid managed desktop release trust", ErrTemplate)
	}
	keys, err := personalrelease.ParseKeySet(raw)
	if err != nil || len(keys) == 0 {
		return "", fmt.Errorf("%w: managed desktop requires embedded release trust", ErrTemplate)
	}
	layout := personalupdate.Layout{Home: filepath.Dir(versions)}
	launcher, err := personalupdate.VerifyProgram(layout, keys, filepath.Base(releaseDir), "hostworker")
	if err != nil {
		return "", fmt.Errorf("%w: the running release's hostworker failed verification: %w", ErrTemplate, err)
	}
	return launcher, nil
}

// bindDesktopObservation routes a frozen argument-free observation to the verified launcher instead of PATH.
func bindDesktopObservation(argv []string) ([]string, error) {
	launcher, err := managedDesktopLauncher()
	if err != nil {
		return nil, err
	}
	home := filepath.Dir(filepath.Dir(filepath.Dir(launcher)))
	return []string{launcher, "-action", "desktop-run", "-home", home, "--", argv[1]}, nil
}
