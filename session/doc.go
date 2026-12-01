// Package session is Cortex's L3 session stack: the long-lived unit that owns
// one conversation, its turn loop, events, memory, tools and persistence.
//
// Layer placement:
//
//	pkg/      L1  dependency-free building blocks
//	agent/    L2  engine, tools, model providers
//	session/  L3  session lifecycle, orchestration and host-facing runtime
//	agentapi/ L4  HTTP/JSON host integration
//
// The root package holds the Session type and the event model. Supporting
// concerns live in subpackages:
//
//	session/factory     builds sessions (tools, memory, policy, tracing)
//	session/client      host-facing client over a session factory
//	session/config      configuration types and provider registry
//	session/chatstore   conversation persistence
//	session/mem         memory compression and long-term memory
//	session/tools       session-level tools (skills, questions)
//	session/permission  tool approval and sandboxed execution
//	session/policy      command policy
//	session/queue       per-session input queue and budget accounting
//	session/trace       trace recording
//	session/task        multi-turn task driver and verification
//	session/proto       transport-neutral session-message protocol
//	session/store       persistent message store
//	session/transport   protocol transport helpers
//	session/runtime     host-neutral session/round lifecycle helpers
//
// Dependencies point downward: the root package must not import its host
// adapters (client, factory), and L3 must not import L4.
package session
