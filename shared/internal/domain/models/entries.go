package models

func effortLevels() []string { return []string{"low", "medium", "high", "xhigh", "max", "ultra"} }

// The rows are generated from versions.json at the root of this module by scripts/versions.py: a person edits that file through the command,
// never the generated Go. Tariffs are the providers' standard rates in 1/10000 USD per million tokens; the sources are listed in
// docs/convetions/backend/VERSIONS.md.
var catalog = newCatalog() //nolint:gochecknoglobals // Fixed registry; public accessors return independent copies.
