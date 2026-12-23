// Package worksessionv1 is the private v1 contract of administrative work
// sessions (concept 08/09, IMPL-050 B-TERM-BE): the Messenger→Orchestrator
// control routes, the host commands that start, interrupt and stop a tmux
// session, and the terminal frames relayed browser↔BFF↔Orchestrator↔host.
// Terminal bytes travel only in frames; they never enter a log, a receipt
// or a Messenger message.
package worksessionv1
