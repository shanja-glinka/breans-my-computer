// Package workerprofilev1 is the wire contract of the configuration of a worker (IMPL-059 B8a1): the saved versions of a
// profile, the resolved document a host receives and the binary manifest of its stdio servers. The types are stdlib-only
// data with JSON tags and hold no behaviour. The domain and the Orchestrator adapters convert them, so this package never
// imports the domain. A secret travels only as its id and version, never as a value.
package workerprofilev1
