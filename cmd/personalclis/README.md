# CLI list of a release

`go run ./cmd/personalclis` reads the version range of every CLI from `clisupport` (the shared code), asks npm for the list of versions and takes **the newest stable version of the range**: no prerelease and no withdrawn one, and the next older one, up to five times, when its native packages are not there for every platform yet. It resolves the native npm packages of that version through `optionalDependencies` and prints JSON with the version, the tarball URL and the SHA-512 integrity for four platforms. The version is chosen only here, when a release is built: on a person's computer the installer takes the version from the signed list. The chosen versions are printed to stderr. The path of the Codex binary is found in the downloaded package after its SHA-512 is checked, and the temporary archive is removed. Run it on a build machine with network access before `release/build.sh`.

`go run ./cmd/personalclis -check <file>` checks a finished list without the network. A missing field, a wrong origin or a version outside the range stops the build. `-tools` does the same for the desktop tools.

The list is read by `personalupdate.CLIInstaller` (the shared code). Tests: `main_test.go`, `cmd/hostworker/cli_test.go` and `release/test_cli_selection.py`.
