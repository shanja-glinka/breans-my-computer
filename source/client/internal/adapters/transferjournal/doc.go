// Package transferjournal is the durable record of worker transfers on one host (IMPL-059 B5b-2). It keeps one
// JSON file per transfer, item and action, replaced atomically and synced: the host writes the intent of an effect
// before the effect and its result after it. Lock serializes the operations on one session item (kind and ref)
// across command ids and restarts. The package knows neither commands nor the launcher; the hostworker application
// owns the rules that read and write these entries.
package transferjournal
