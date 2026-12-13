.PHONY: install test lint run
PORT ?= 8080

install:
	uv sync --frozen

test: install
	uv run pytest

lint: install
	uv run ruff check .
	uv run ruff format --check .

# Local run: MCP endpoint at http://localhost:8080/mcp. Without
# UPSTREAM_BASE_URL the example tools answer from built-in sample data.
run: install
	uv run uvicorn app.main:app --reload --port $(PORT)
