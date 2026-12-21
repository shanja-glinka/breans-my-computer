// Package thread holds the domain model of the discussion slice (IMPL-005,
// decisions D-35 and D-36): a thread opened by a person with a request
// message, the reply messages of its discussion, the participants of a
// private thread and the access rules that decide who may read, post and
// change visibility.
//
// The package depends only on the standard library and on the sibling
// package user for the acting person. It knows nothing about HTTP, SQL or
// events and reports every business outcome through sentinel errors.
package thread
