# Workstream: defining MCP servers in the app

Branch `feature/in-app-mcp-servers`.

**Goal.** Connect an MCP server that already runs somewhere (a vendor's
hosted server, a team's own service) by pasting its URL, so its tools can
be granted to crews and used by their agents, without a platform engineer
writing a `RemoteMCPServer` by hand.

**In scope**

- Register a remote MCP server: URL, transport (streamable HTTP or SSE),
  and how it authenticates: a static header or token (stored encrypted,
  write-only, as in ADR 0017), Substrate credential injection, or the
  Actor JWT audience scheme the tool servers use.
- Discover its tools (through the same SSRF-guarded client as
  integrations), show them, and refresh on demand; show kagent's discovery
  status.
- Grant tools to crews (crew tool grants) and pick them in the agent
  editor; per-tool approval defaults.
- Egress: the `EgressPolicy` that lets Actors reach the server's host,
  created or proposed with the server.
- Who may: platform engineers for organisation-wide servers; crew
  maintainers for their crew's; audited.

**Open questions**

- Organisation-wide servers need a platform engineer's review before crews
  can be granted them, or not.
- How OAuth-protected MCP servers (per-person consent) fit: probably later.

**Not in scope.** Running the server (that is "deploying MCP servers
directly"); defining agents.
