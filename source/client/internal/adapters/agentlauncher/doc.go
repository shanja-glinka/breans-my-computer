// Package agentlauncher is the host worker's client of the root-owned agent
// launcher (projects/ops/viena/provision.sh): it builds `sudo -n <launcher>`
// invocations that run provider CLIs as the isolated agent user in transient
// systemd units, opens session trees to the agent group, delivers signals and
// consumes the root completion proof. A user's own provider key reaches the
// launcher only as the first stdin line (--secret-stdin), never argv or the
// host worker environment (IMPL-050 D-B).
package agentlauncher
