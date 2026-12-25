package worksession

// SocketOf exposes the server socket of a session to the package's tests.
func SocketOf(t *Tmux, key string) string { return t.socketOf(key) }

// LegacySocket exposes the shared server socket of earlier versions to the package's tests.
func LegacySocket(t *Tmux) string { return t.legacy }

// ConfigFile exposes the server configuration file to the package's tests.
func ConfigFile(t *Tmux) string { return t.conf }
