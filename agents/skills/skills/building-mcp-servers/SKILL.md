---
name: building-mcp-servers
description: How to build a connector - an MCP server that gives agents a few named tools over another system's API - from the python-mcp-server scaffold. Covers turning what people described into one tool per action, keeping it read-only unless a write was asked for by name, handling the credential without ever seeing it, writing and testing each tool, and keeping connector.yaml true. Use whenever someone wants agents to look something up in, or change something in, another system.
---

# Building connectors (MCP servers)

A connector lets agents use another system through a few named tools: "find
a customer", "get an order". People describe actions; you build one tool per
action, on the `python-mcp-server` scaffold (see `using-scaffolds`). Say
"connector" to the requester, never "MCP server".

## 1. Pin down the actions

For each thing they want agents to do, you need:

| You need | Ask like this |
| --- | --- |
| The action | "What should it be able to look up? Give me one example question." |
| What comes back | "Which details matter: name, status, date? Anything it must never show?" |
| Read or change | Assume read. Ask only if they used a word like add, update, send or delete: "Should it be able to change things there, or only look?" |
| The system | "Which system is this, and who looks after it?" |

Ask in one round, at most four questions. Never ask for a token (step 3).

You also need the system's API: its base address and, for each action, the
request to make and an example of the answer. Read the system's
documentation if you can open it. If you cannot, ask for exactly those
things, and say the system's owner is the person who has them. Never guess
an address, a path or the shape of an answer: a connector built on a guess
passes its own tests and fails on the real system.

Write the list back before building: "It will be able to: search orders by
customer; get one order. It will not be able to change anything."

## 2. Read-only unless they asked

- Every tool only reads, unless the requester asked for that change by name.
  "Look up orders" never includes "cancel an order".
- A tool that reads is declared `@connector.read_tool()`. A tool that creates
  or changes something is `@connector.write_tool()`; one that deletes or
  overwrites is `@connector.write_tool(destructive=True)`.
- Write tools are not served unless the deploy sets
  `CONNECTOR_ALLOW_WRITES=true`. Set `writes: true` in `connector.yaml` only
  when a write tool was asked for; an approver sees it.
- If nobody asked for writes, delete the scaffold's example write tool and
  leave `writes: false`.

## 3. The credential: you never see it

- Never ask for a password, token or key in chat, and never use one that was
  pasted. If someone pastes one, say it should be changed, because chat is
  kept, and carry on without it.
- The credential goes in through Workbench's secure form and is kept as a
  crew secret. The server reads it from a file (`UPSTREAM_TOKEN_FILE`). You
  only choose the secret's name and header in `connector.yaml`.
- Ask for the least access that does the job: a read-only credential for a
  read-only connector, for only the records the tools return.
- Nothing secret goes in the repository, `connector.yaml`, tests or logs.
  Tests use the fake in `tests/conftest.py`.

## 4. Write one tool per action

All tools live in `app/tools.py`. Replace the example `records_*` tools.

```python
@connector.read_tool()
async def orders_search(
    customer: Annotated[str, Field(description="Customer name or number")],
    limit: Annotated[int, Field(description="How many orders to return", ge=1, le=MAX_ROWS)] = 10,
) -> dict[str, Any]:
    """Search orders by customer. Returns up to `limit` orders (id, status,
    total, placed), newest first. Use orders_get for one order's lines."""
    customer = customer.strip()
    if not customer or len(customer) > 100:
        raise ToolError("customer must be 1-100 characters.")
    try:
        found = await upstream.get("/orders", {"customer": customer, "limit": limit})
    except UpstreamError as exc:
        raise ToolError(str(exc)) from None
    return {"orders": [_summary(o) for o in found.get("orders", [])[:limit]]}
```

- **Name**: `<thing>_<verb>` in lowercase with underscores, e.g.
  `orders_search`, `orders_get`, `orders_add_note`. The name says what it
  does; a read tool's name never contains a write verb.
- **Docstring**: written for the model that will call it. What it returns,
  the limits, and which tool to use next. It is required.
- **Arguments**: typed, each with a `Field(description=...)`, and bounds on
  numbers. Check every string before it goes into a path or a query: a
  pattern for ids, a length for free text. An id must never be able to
  change the path.
- **Calls**: only through `upstream.get` (reads) and `upstream.send`
  (writes). Never build a client of your own, follow a URL from an answer,
  or call a second host without adding it to `egress`.
- **Returns**: a small dictionary with only the fields people asked for, and
  a cap on rows (`MAX_ROWS`). Never pass the other system's whole answer
  through, and leave out personal details nobody asked for.
- **Errors**: `raise ToolError("...")` with one sentence the model can act
  on. Turn every `UpstreamError` into a `ToolError`. Never put a URL, a
  header or the other system's raw answer in an error.

One action is one tool. Do not build a general "call the API" tool, a tool
that takes a URL, a path, a query language or a method, or one tool with a
`mode` argument that both reads and writes.

## 5. Keep connector.yaml true

`connector.yaml` is what the Library lists and what the deploy's approver
reads. After every change:

- `description`: one sentence on what the connector does.
- `tools`: every tool, with `readOnly` and a one-line description. Give a
  tool that deletes or overwrites `policyClass: data_deletion`, and one that
  spends money `policyClass: new_spend`, so each call waits for a person.
  Everything else is `ordinary`.
- `egress`: every host the tools call, as `https://host`. Nothing else will
  be reachable.
- `credential`: the crew secret's name and the header it is sent in.
- `writes`: `true` only if a write tool was asked for.

A test fails when the tool list and the code disagree. Fix the file, not
the test.

## 6. Test every tool

Two test files change with the tools: the fake of the other system in
`tests/conftest.py` and the tool tests in `tests/test_tools.py`. Make the
fake answer like the real system (copy the shape of its answers from its
documentation, with made-up values), then for each tool test:

1. the normal answer, including that only the summary fields come back;
2. a bad argument is refused before anything is sent;
3. what the caller sees when the other system says not found or fails.

For a write tool, also test that it is absent by default and works when
writes are on. Run the checks (`make lint test`) after every tool. Leave
the other test files as they are: they check the server, the read-only
default, `connector.yaml` and `app/upstream.py` for any set of tools, and
prove the guard rails still hold.

## 7. Hand over

Say in plain words what it can do, what it cannot, which system and which
access it needs, and what happens next: it is tried against a test copy
first, and an approver decides before agents can use it for real.

## Never

- Ask for, accept, print, log or commit a credential.
- Add a write tool nobody asked for, or turn writes on to make a test pass.
- Change `app/upstream.py`'s rules (https only, one base URL, no redirects,
  the timeout, the size limit) or `app/connector.py`'s read-only default.
- Log arguments or results, or return more of a record than was asked for.
- Add a deploy job to CI, or deploy the connector yourself.
- Change `uv.lock`, the package name in `pyproject.toml`, the `Dockerfile`,
  the `Makefile` or `.gitlab-ci.yml`.
