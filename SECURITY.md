# Security Policy

## Reporting a vulnerability

Please **do not open a public issue** for a security problem. Use GitHub's
private vulnerability reporting:

1. Open the repository's **Security** tab.
2. Choose **Report a vulnerability**.
3. Include a minimal reproduction, affected version/commit, impact, and any
   suggested fix.

You will receive an acknowledgement within **3 business days** and a triage
decision within **7 business days**. We aim to ship a fix for critical issues
within **30 days** and will coordinate disclosure with you.

## Supported versions

| Version | Status |
|---|---|
| `dev` / next major (`v2.x`) | Full support |
| Latest `v1.x` tag | Security fixes, best effort |
| Older tags | Unsupported |

v1.x tags predate the release policy in [VERSIONING.md](VERSIONING.md); the
next breaking release is v2.0.0.

## Trust boundaries

Cortex runs untrusted model output and may execute tools. Treat the following
as security-relevant:

### Trusted

- Host configuration, provider credentials, and the `Config` passed to the
  factory.
- Credential `!command` values: when `AllowCommands` is enabled, the command is
  executed with `sh -c`. Only enable it for configuration you control.
- The host's `ConversationStore`, approval broker, and extension code.

### Untrusted

- Model output, tool arguments, fetched web content, repository files, MCP
  servers, and skill/skill-command content.

### Enforced controls

- **SSRF**: `WebFetch` rejects loopback, private, link-local, multicast, and
  metadata addresses, re-checks the connected IP in the dialer, and validates
  every redirect. When an HTTP proxy is configured, final resolution happens at
  the proxy; set `transport.Proxy = nil` if strict isolation is required.
- **Response size**: `WebFetch` reads at most 5 MiB regardless of
  `Content-Length`.
- **Filesystem confinement**: tools resolve symlinks in the existing prefix
  before checking workspace containment; explicit approvals are required
  outside the workspace.
- **Command policy**: `CommandPolicy` runs before execution and fails closed on
  empty/unknown decisions. It does not replace permission rules or approvals.
- **Approval**: risky tools can require a broker decision; a nil broker is
  treated as deny by the pipeline.
- **Background shells**: managers are per session/factory, capped at 4 MiB per
  stream by default, and cancelled on close.
- **Secrets**: memkit redacts common secret patterns; transcript/trace output
  still contains model and tool payloads, so protect those directories.

## Sandbox limitations

`pkg/sandbox` provides process-level execution with working-directory and
environment controls. It is **not** a kernel sandbox. Running hostile code
requires an external isolation backend (gVisor, microVM, seccomp/landlock) and
network egress policy at the host level.

## Hardening checklist for hosts

- Run with a non-root user and a read-only root filesystem where possible.
- Restrict outbound network access; do not rely on the agent's SSRF checks as
  the only egress control.
- Keep `AllowCommands` disabled unless configuration is trusted.
- Set per-tenant quotas, token budgets, and concurrency limits.
- Protect trace, transcript, and credential directories with restrictive
  permissions.
- Subscribe to GitHub security advisories for dependency updates.
