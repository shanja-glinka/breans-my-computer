package workruntime

import "path/filepath"

// ProtectedHomeDirs names the locations reserved for system files, credentials, provider CLIs and WorkCore under the owner's home.
func ProtectedHomeDirs() []string {
	return []string{".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config", ".claude", ".codex", ".breans", "Library"}
}

// OwnerFolderPolicy builds the common folder policy used by WorkCore and the host that applies changes from its private journal.
func OwnerFolderPolicy(home string, uid int, systemRoots []string, extra ...string) FolderPolicy {
	pol := FolderPolicy{Home: home, UID: uid, SystemRoots: systemRoots, HomeUnknown: home == ""}
	if !pol.HomeUnknown {
		for _, dir := range ProtectedHomeDirs() {
			pol.Protected = append(pol.Protected, filepath.Join(home, dir))
		}
	}
	for _, dir := range extra {
		if dir != "" {
			pol.Protected = append(pol.Protected, dir)
		}
	}
	return pol
}
