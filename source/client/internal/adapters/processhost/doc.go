// Package processhost owns the bounded lifetime of one provider CLI process
// group for the host worker: explicit environment and directory, TERM then
// KILL after a grace period, an RSS watchdog and bounded output.
package processhost
