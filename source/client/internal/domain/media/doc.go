// Package media is the domain of uploaded files (IMPL-008, D-44): the one
// list of allowed types with their kind and icon, the resolution of a
// sniffed content type and file name into an allowed type, the Media entity
// with its stored variants (original, cover, thumbnail), the object keys
// under which they live and the access rules of a file. A file inherits the
// access of the thread it is attached to; an unattached file is visible to
// its owner only. The package depends on the standard library only.
package media
