// Package worksqlite implements the local store of the Work runtime (IMPL-067 B2)
// on SQLite. One database file holds the state of every work, its journal, the
// receipts of its commands and its outbox, and each command commits its changes
// in one write transaction. The store implements [workstate.Store], [workstate.Catalog] and
// [workstate.Outbox]. Its data directory belongs to one process at a time, and the
// schema is migrated on open.
//
// The assistant journal stores ordered input, routed attempts and private
// publication alongside the existing Work journal. A typed acknowledgement
// belongs to its original scope and key, including after a store reopen.
package worksqlite
