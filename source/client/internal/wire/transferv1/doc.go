// Package transferv1 is the wire contract of the archive routes of a worker-to-worker transfer
// (IMPL-059 B5b-1b). A source host uploads the archive of one item to the Orchestrator and a target
// host downloads it back. The routes are streams, so their claims are signed and checked before the
// body is read, and their own route class keeps them apart from the other host routes. The package
// holds only constants, the signed [Claims] and the path and id helpers, and imports nothing but the
// standard library, so the Orchestrator's HTTP, storage and application layers share one vocabulary.
package transferv1
