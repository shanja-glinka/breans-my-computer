package orchestration

// SystemRoots are the directories no work folder may lie in (IMPL-067 B4 item 10, N5): the system, library and device
// trees. It is the one list behind both checks of a work folder, the local work core's (registration and workspace
// question) and the host's (every turn), so a folder that the work core accepts is never one the host refuses as a
// system directory. On macOS /private holds what /tmp, /var and /etc link to, so a folder under any of them is inside
// it once its links are resolved. User folders such as /Users/<user>/..., /Volumes/... and /home/<user>/... are not in it.
func SystemRoots() []string {
	return []string{"/etc", "/usr", "/bin", "/sbin", "/System", "/Library", "/Applications", "/private", "/var", "/dev", "/proc", "/sys", "/boot", "/root"}
}

// InSystemRoots reports whether the clean absolute path is one of the roots or lies under one of them.
func InSystemRoots(roots []string, path string) bool {
	for _, root := range roots {
		if Within(root, path) {
			return true
		}
	}
	return false
}

// InSystemTmp reports whether the clean absolute path lies in the system temporary directory, in its real spelling
// ([SystemTmp]); on Linux that directory is not among [SystemRoots].
func InSystemTmp(path string) bool { return Within(SystemTmp(), path) }

// InSystemDirectory reports whether the clean absolute path, with its links resolved by the caller, lies in a system
// directory: under [SystemRoots] or in the system temporary directory.
func InSystemDirectory(path string) bool {
	return InSystemRoots(SystemRoots(), path) || InSystemTmp(path)
}

// SystemDirectories are the directories a work folder may not lie in, as one list for a policy that has no access to
// this package: [SystemRoots] and the real path of the system temporary directory ([SystemTmp]).
func SystemDirectories() []string { return append(SystemRoots(), SystemTmp()) }
