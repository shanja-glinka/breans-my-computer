// Package worknote keeps the note of a work in the folder of its project and reads the notes of earlier works there (IMPL-071 step З7,
// D-141, D-143). The directory of the notes lies outside git: <git-common-dir>/breans for a repository, shared by the main tree and its
// copies, and <folder>/.breans for a folder that is no repository. Writing goes through a pinned directory handle without following links,
// to a temporary file of the owner alone, synced, renamed over the note and synced again. Reading is the reading of untrusted data: file
// names have one form, a size is checked before a byte is read, the header is checked, and a branch is checked by git.
package worknote
