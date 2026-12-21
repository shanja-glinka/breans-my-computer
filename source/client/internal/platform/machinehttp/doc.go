// Package machinehttp is the one JSON-over-HTTP helper of private machine
// routes (POST /internal/v1/<resource>:<verb>, 10-IMPLEMENTATION-DESIGN
// §1.6). It encodes and decodes versioned [wire] DTOs, maps [wire.Code] to
// HTTP statuses and back, and delegates request signing to the caller.
// It carries no product rules; adapters of every service use it.
package machinehttp
