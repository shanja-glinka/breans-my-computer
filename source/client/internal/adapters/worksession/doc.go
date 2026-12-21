// Package worksession is the host-side owner of interactive agent sessions
// (концепт 09 §1, §5, §7, §17): one private tmux server per session (its
// socket s-<key> in the host's 0700 tmux directory), sessions named by an
// opaque key, PTY clients for viewing and writing
// (creack/pty), Ctrl+C into the session pane and a verified stop of the
// whole process group. The agent's task and private instructions never
// travel in argv (visible to ps): the task is pasted from a 0600 file
// through a tmux buffer and instructions are read from a 0600 file. The tmux server is configured so that no client key
// reaches tmux itself (no prefix, no bindings, no mouse; a program's OSC 52
// copy passes on to the clients, no query reads a buffer of another session) and
// no shell is ever started implicitly: commands always run as argv. The
// shell after the agent (owner decision, 5 Oct 2026) is part of the session
// command itself (shell.go; the root launcher's session mode on a shared
// host): it runs in the same folder and sandbox and reports its phase
// through the pane title.
// Terminal bytes are returned to the caller only; nothing here logs them.
package worksession
