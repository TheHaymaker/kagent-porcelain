# workbench-connector

A connector built from the **python-mcp-server** golden path: an MCP server
that gives Workbench agents a few named tools over one other system's HTTP
API. It serves MCP over Streamable HTTP at `/mcp`, keeps no state, and is
read-only unless writes are switched on.

## Run it

```sh
make test   # install locked dependencies with uv, run the tests
make run    # MCP endpoint at http://localhost:8080/mcp
make lint
```

Without `UPSTREAM_BASE_URL` the tools answer "not connected yet". Tests use a
fake of the other system and need no network or credentials.

## Layout

| Path | What it is |
| --- | --- |
| `app/tools.py` | The tools: one function per action. Most changes happen here |
| `app/connector.py` | `read_tool` and `write_tool`; write tools exist only when writes are on; one log line per call |
| `app/upstream.py` | The only way out to the other system: one base URL, credential from a file, timeout, size limit |
| `app/main.py` | The server: `/mcp`, `/healthz`, request logging |
| `app/logging_config.py` | One JSON object per log line, with Cloud Logging `severity` and trace fields |
| `connector.yaml` | The tools, which only read, the hosts called and the credential's name. The Library and the deploy approver read this |
| `tests/test_tools.py`, `tests/conftest.py` | Tests for the tools, and the fake of the other system. They change with the tools |
| `tests/` (the rest) | The guard rails: the server, the read-only contract, `connector.yaml`, the upstream rules, logging. They stay as they are |
| `Dockerfile` | Two-stage, non-root image; listens on `$PORT` |
| `.gitlab-ci.yml` | Test, then build the image into Artifact Registry. No deploy job |
| `IAM.md` | What the connector may reach, who may call it, who may deploy |
| `scaffold.yaml` | Golden-path manifest |

## Configuration

| Variable | Purpose |
| --- | --- |
| `PORT` | Port to listen on (8080) |
| `UPSTREAM_BASE_URL` | The other system's API, `https://...`. One origin; requests never leave it |
| `UPSTREAM_TOKEN_FILE` | Path of the mounted file holding the credential. Read on every call |
| `UPSTREAM_AUTH_HEADER`, `UPSTREAM_AUTH_PREFIX` | How the credential is sent. Default `Authorization` and `Bearer ` |
| `CONNECTOR_ALLOW_WRITES` | `true` serves the write tools. Anything else: read-only |
| `MCP_ALLOWED_HOSTS` | Comma-separated `Host` values to answer to. Unset: any |
| `CONNECTOR_CALLER_TOKEN_FILE` | File holding the token callers send as `Authorization: Bearer <token>` (IAM.md, section 2). Unset in a cluster: every call is refused. Unset elsewhere: no check |
| `GOOGLE_CLOUD_PROJECT` | Enables trace correlation in logs |
| `LOG_LEVEL` | Default `INFO` |

## Endpoints

- `GET /healthz` - liveness; does not call the other system.
- `POST /mcp` - MCP Streamable HTTP, stateless, JSON answers.

## Adding a tool

1. In `app/tools.py`, write an `async` function with typed arguments and a
   docstring written for the model, under `@connector.read_tool()`. Use
   `@connector.write_tool()` only for something the requester asked to change.
2. Check every argument, call `upstream.get` (or `upstream.send` for a write),
   and return only the fields people asked for, with a cap on rows.
3. Raise `ToolError("...")` with a sentence the model can act on.
4. List the tool in `connector.yaml`, and its host under `egress` if new.
5. Make the fake in `tests/conftest.py` answer like the other system, and
   test the tool in `tests/test_tools.py`: the normal answer, a bad argument,
   and what the caller sees when the other system fails. Leave the other test
   files alone.

## What is logged

One line per request and one per tool call: the tool, the outcome, how long it
took and who asked. Never arguments, results, the credential, or the other
system's URLs with their query.
