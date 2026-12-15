# workbench-app

An internal web tool built from the **python-fastapi-cloudrun** golden path:
FastAPI, server-rendered Jinja2 pages with HTMX, running on Cloud Run behind
Identity-Aware Proxy.

## Run it

```sh
make test   # install locked dependencies with uv, run the tests
make run    # http://localhost:8080, signed in as $LOCAL_DEV_USER (default dev@example.com)
make lint
```

## Layout

| Path | What it is |
| --- | --- |
| `app/main.py` | Routes, request logging, security headers, and `MESSAGES`: the plain sentences people see when input is refused |
| `app/identity.py` | The signed-in user from IAP (on Cloud Run, always from the verified IAP JWT) |
| `app/logging_config.py` | One JSON object per log line, with Cloud Logging `severity` and trace fields |
| `app/store.py` | `MemoryStore` (default) and `FirestoreStore` for data that must persist; `make_store()` picks one |
| `app/templates/` | Jinja2 pages; `_board.html` (form and list) and `_items.html` (list alone) are the parts HTMX swaps; `error.html` is the page for a 404 or a crash |
| `app/static/workbench-app.css` | The shared starter look (a copy; do not edit). Its top comment lists the classes |
| `app/static/app.css` | This app's own styles, loaded after it |
| `app/static/app.js` | Shows a message when a request fails without an answer (offline, signed out, a crash) |
| `app/static/htmx.min.js` | Vendored htmx 2.0.4 (no CDN, so the CSP stays `'self'`) |
| `tests/` | pytest suite |
| `Dockerfile` | Two-stage, non-root image; listens on `$PORT` |
| `.gitlab-ci.yml` | Test, then build the image into Artifact Registry. No deploy job. |
| `IAM.md` | Runtime service account and who may deploy |
| `scaffold.yaml` | Golden-path manifest |

## Configuration

| Variable | Purpose |
| --- | --- |
| `PORT` | Set by Cloud Run (8080) |
| `GOOGLE_CLOUD_PROJECT` | Enables trace correlation in logs |
| `IAP_AUDIENCE` | The IAP JWT audience. Unset on Cloud Run: the service's own, from the metadata server |
| `LOCAL_DEV_USER` | Local runs only; ignored on Cloud Run |
| `LOG_LEVEL` | Default `INFO` |
| `APP_STORE` | `memory` or `firestore`; default `DEFAULT_STORE` in `app/store.py` (`memory`) |

## Endpoints

- `GET /healthz` - liveness, no sign-in, no dependencies.
- `GET /` - the page.
- `POST /items` - HTMX action; returns the board fragment (form and list).
- `POST /items/{id}/toggle` - HTMX action; returns the list fragment, so a
  half-typed new item is not lost.

## Screens

The starter screen shows every state a screen needs; keep them when you
replace the example. Refused input comes back as the same fragment with a
plain sentence next to the field (`MESSAGES` in `app/main.py`; the store
raises `InvalidInput` with a code, never text for people) and what was typed
still in place. An item that has gone is said so above the list. `.busy`
shows while a request runs, and `app/static/app.js` covers failures the
server cannot answer. The Content-Security-Policy allows no inline styles or
scripts: no `style=` attributes, no `<style>` or inline `<script>`, and HTMX's
own indicator styles stay off (`htmx-config` in `base.html`).

## Keeping data

`MemoryStore` resets on every restart and is per instance. For data that must
survive, set `DEFAULT_STORE = "firestore"` in `app/store.py` (or `APP_STORE`
on the service). `FirestoreStore` uses the project's `(default)` Firestore
database with the service's own identity (needs `roles/datastore.user`, see
`IAM.md`) and keeps items in the `<app name>-items` collection. Add more
collections the same way, always prefixed with the app's name. Tests use
`MemoryStore` and a fake Firestore client; they need no credentials.
