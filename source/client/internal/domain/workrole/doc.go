// Package workrole is the domain of the work roles of IMPL-067 B4: a role of a task assignment is a versioned,
// immutable set of instructions, a work folder mode and capabilities, kept apart from the discussion role of an
// agent behaviour (Behavior.Role). It owns the grammar of keys and capability names and the catalogue of the MCP
// tools a role may ever name; a capability is the only thing that grants a tool, the instructions grant nothing.
package workrole
