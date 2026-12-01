// Package memory defines the host-facing contracts for long-term memory.
//
// The package is deliberately narrow: it owns the item shape and the
// Provider interface, but not any storage, database, or product concept.
// Hosts (for example Dojo) implement Provider on top of their own memory
// store; the recall engine in agent/memory/recall consumes it.
//
// Layering: agent/memory is L2 and must not import session/, agentapi/, or
// product packages. Optional in-memory implementations for tests live in
// agent/memory/store.
package memory
