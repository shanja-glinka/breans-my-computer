// Package personalrelease is the domain of signed releases of the «Мой
// компьютер» host program (IMPL-059 B15): the release manifest, the trusted key
// set, the key transitions that let a client which missed a rotation reach a
// newer key, and the rule that decides whether a verified candidate may be
// installed. The package is pure: it parses the bytes it is given, checks
// signatures over them and compares numbers. It never touches files, the
// network or the clock; the signing tool that reads and writes files is
// cmd/releasesign, and the updater that downloads releases is a later block.
// The package depends on the standard library only.
//
// # Formats
//
// A published release is a directory holding release.json, release.json.sig
// and the payload files that the manifest names. The signature covers the
// exact bytes of release.json; those bytes are never re-encoded before
// verification.
//
//	release.json       {"schema":1,"release":"<12 hex>","serial":<uint64>,
//	                    "files":[{"name":"…","sha256":"<64 hex>","size":<int>}],
//	                    "keys":{"next":{"n":<int>,"key":"<base64>"}}}
//	                    ("keys" is optional and read-only here: ParseManifest checks it, EncodeManifest never writes it)
//	release.json.sig   standard base64 of the 64-byte ed25519 signature, one line
//	keys/<n>.json      {"schema":1,"n":<n>,"key":"<base64 public key>"}, n >= 2
//	keys/<n>.json.sig  base64 ed25519 signature by key n-1 over the exact bytes of keys/<n>.json
//	release-keys.json  {"schema":1,"keys":[{"n":1,"key":"<base64 public key>"}]}
//
// Key 1 is the root of the key chain. release-keys.json is embedded in every
// build and lists the keys that the build trusts; an empty list ("keys":[])
// keeps updates disabled, and that is the state of the repository until the
// owner commits a real public key. A public key is 32 bytes of base64 in the
// standard alphabet. Its key id is the first 16 lowercase hex digits of
// sha256 over those 32 bytes (KeyID).
//
// Decoding is strict for every document: unknown fields, duplicate object
// keys, trailing data, a wrong "schema" and out-of-range values are rejected.
// A manifest is capped at MaxManifestBytes and holds at most MaxFiles files.
// Signature text is capped at 128 bytes after surrounding whitespace is removed.
//
// # File names
//
// A payload name is either a hashed name, "<base>-<16 hex>", or one of the
// plain names that installers depend on: breans.sh, install.sh and shim.sh. The
// base is lowercase letters and digits, optionally joined by single hyphens,
// and the hex suffix must be the first 16 digits of the file's sha256. FinalName
// is the only rule for this; a hashed name whose suffix does not match the
// content is refused rather than renamed. A name is at most 64 bytes, so it is
// always a safe basename with no path separators.
//
// # Trust and admission
//
// A client starts from its anchors (the keys built into the program plus the
// keys it has stored) and walks the transitions in keys/ with Walk. Every
// transition above the newest key must be n = highest+1, signed by the key with
// n-1, and must carry a key that the walk has not met before. A transition at an
// index the trusted set still holds must restate that key, and one at a retired
// index is skipped unverified, so a client that keeps only recent keys still
// accepts a feed that serves the whole chain. The trusted set after a walk is the
// newest two keys, however long the chain. Verify then accepts the manifest only
// if one of the walked keys verifies its signature. Verify checks the signature
// before it decodes the JSON.
//
// Admit decides whether a verified manifest may be installed. A candidate
// is admitted when its serial is not in the rejected list and is above the
// highest installed serial of its origin (the serial is kept per feed origin, D-175, so a computer can move between
// servers while a rollback within one server stays refused). The pending serial, which is recorded before a
// switch, is passed as a parameter so that a candidate whose serial is
// already recorded as pending is admitted again.
package personalrelease
