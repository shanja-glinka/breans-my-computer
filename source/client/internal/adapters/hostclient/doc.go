// Package hostclient implements [ports.HostLink], the host worker's client
// of the Orchestrator pull protocol wire/hostv1 (IMPL-044 §5.4). Every call
// is signed with the host's own key; the host opens no listener.
package hostclient
