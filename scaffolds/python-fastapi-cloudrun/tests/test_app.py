from tests.conftest import IAP_ALICE


def test_healthz_needs_no_sign_in(client):
    response = client.get("/healthz")
    assert response.status_code == 200
    assert response.json() == {"status": "ok"}


def test_pages_require_sign_in(client):
    assert client.get("/").status_code == 401
    assert client.post("/items", data={"title": "x"}).status_code == 401


def test_index_shows_signed_in_user(client):
    response = client.get("/", headers=IAP_ALICE)
    assert response.status_code == 200
    assert "Signed in as alice@example.com" in response.text
    assert "No items yet." in response.text
    assert response.headers["Content-Security-Policy"].startswith("default-src 'self'")


def test_add_item_records_who_added_it(client):
    response = client.post("/items", data={"title": "Order toner"}, headers=IAP_ALICE)
    assert response.status_code == 200
    assert "Order toner" in response.text
    assert "added by alice@example.com" in response.text
    assert 'id="board"' in response.text


def test_add_item_rejects_blank_title_inline(client):
    response = client.post("/items", data={"title": "   "}, headers=IAP_ALICE)
    assert response.status_code == 200
    assert 'role="alert"' in response.text
    assert "Type a name for the item" in response.text
    # Plain words only: never the store's own wording or a field name.
    assert "must not be empty" not in response.text
    assert 'aria-invalid="true"' in response.text


def test_refused_input_stays_in_the_field(client):
    long_title = "x" * 201
    response = client.post("/items", data={"title": long_title}, headers=IAP_ALICE)
    assert "too long" in response.text
    assert f'value="{long_title}"' in response.text


def test_unknown_refusals_get_a_plain_fallback(client, monkeypatch):
    from app.store import InvalidInput

    def refuse(title, created_by):
        raise InvalidInput("something_new", "internal detail")

    monkeypatch.setattr(client.app.state.store, "add", refuse)
    response = client.post("/items", data={"title": "x"}, headers=IAP_ALICE)
    assert "That did not work." in response.text
    assert "internal detail" not in response.text


def test_item_titles_are_html_escaped(client):
    response = client.post("/items", data={"title": "<script>x</script>"}, headers=IAP_ALICE)
    assert "<script>x</script>" not in response.text
    assert "&lt;script&gt;" in response.text


def test_toggle_marks_item_done(client):
    client.post("/items", data={"title": "Book room"}, headers=IAP_ALICE)
    response = client.post("/items/1/toggle", headers=IAP_ALICE)
    assert response.status_code == 200
    assert 'class="title done"' in response.text
    # The state is words, not only a glyph or a colour.
    assert "Done" in response.text
    assert "Reopen" in response.text
    # Only the list is swapped, so a half-typed new item is not lost.
    assert 'id="items"' in response.text
    assert "<form" not in response.text


def test_toggle_unknown_item_says_so_in_the_list(client):
    # HTMX would not swap a 404, and the click would look ignored.
    response = client.post("/items/99/toggle", headers=IAP_ALICE)
    assert response.status_code == 200
    assert 'role="alert"' in response.text
    assert "no longer in the list" in response.text
    assert 'id="items"' in response.text


def test_toggle_buttons_are_named_after_their_item(client):
    client.post("/items", data={"title": "Book room"}, headers=IAP_ALICE)
    page = client.get("/", headers=IAP_ALICE).text
    assert 'aria-label="Mark done: Book room"' in page
    assert ">Mark done</button>" in page


def test_pages_have_no_inline_styles_or_scripts(client):
    # The Content-Security-Policy would block them (and the browser would log it).
    client.post("/items", data={"title": "Book room"}, headers=IAP_ALICE)
    page = client.get("/", headers=IAP_ALICE).text
    assert "style=" not in page and "<style" not in page
    assert "<script>" not in page and "onclick" not in page
    assert '"includeIndicatorStyles": false' in page
    assert "style-src 'self'" in client.get("/").headers["Content-Security-Policy"]


def test_error_pages_are_readable_not_json(client):
    response = client.get("/no-such-page", headers=IAP_ALICE)
    assert response.status_code == 404
    assert "Page not found" in response.text
    assert response.headers["content-type"].startswith("text/html")


def test_crashes_show_a_plain_page(monkeypatch):
    from fastapi.testclient import TestClient

    from app.main import create_app
    from app.store import MemoryStore

    store = MemoryStore()
    monkeypatch.setattr(store, "list", lambda: 1 / 0)
    client = TestClient(create_app(store), raise_server_exceptions=False)
    response = client.get("/", headers=IAP_ALICE)
    assert response.status_code == 500
    assert "Something went wrong" in response.text
    assert "ZeroDivisionError" not in response.text


def test_static_htmx_is_served(client):
    response = client.get("/static/htmx.min.js")
    assert response.status_code == 200
    assert "htmx" in response.text[:200]


def test_page_loads_the_stylesheets_and_the_failure_script(client):
    page = client.get("/", headers=IAP_ALICE).text
    for name in ("workbench-app.css", "app.css", "app.js"):
        # A path, not an absolute URL: behind a proxy (Workbench's preview)
        # the Host is the service's own address, and an absolute link would
        # send the browser there, where the CSP and the sign-in block it.
        assert f'"/static/{name}"' in page
        assert client.get(f"/static/{name}").status_code == 200
    # app.js shows request failures here (offline, signed out, a crash).
    assert 'id="page-error"' in page
    assert "htmx:responseError" in client.get("/static/app.js").text
