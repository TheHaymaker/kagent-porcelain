import anyio
import httpx
import pytest

from app.upstream import NotConnected, Upstream, UpstreamError


def make(handler, **kwargs) -> Upstream:
    return Upstream(
        "https://records.example.com/api/", transport=httpx.MockTransport(handler), **kwargs
    )


def run(coro_fn, *args):
    return anyio.run(coro_fn, *args)


def test_get_reads_json_under_the_base_url():
    seen = []

    def handler(request):
        seen.append(request)
        return httpx.Response(200, json={"ok": True})

    assert run(make(handler).get, "/records", {"q": "a b"}) == {"ok": True}
    assert str(seen[0].url) == "https://records.example.com/api/records?q=a+b"
    assert "authorization" not in seen[0].headers


def test_the_credential_comes_from_a_file_and_follows_rotation(tmp_path):
    token = tmp_path / "token"
    token.write_text("first\n")
    seen = []

    def handler(request):
        seen.append(request.headers["x-api-key"])
        return httpx.Response(200, json={})

    upstream = make(handler, token_file=str(token), auth_header="X-Api-Key", auth_prefix="")
    run(upstream.get, "/records")
    token.write_text("second")
    run(upstream.get, "/records")
    assert seen == ["first", "second"]


def test_a_missing_or_empty_credential_is_an_error_that_names_no_path(tmp_path):
    for path in (tmp_path / "absent", tmp_path / "empty"):
        if path.name == "empty":
            path.write_text("  \n")
        upstream = make(lambda r: httpx.Response(200, json={}), token_file=str(path))
        with pytest.raises(UpstreamError) as exc:
            run(upstream.get, "/records")
        assert str(tmp_path) not in str(exc.value)


def test_errors_never_carry_the_credential_or_the_body(tmp_path):
    token = tmp_path / "token"
    token.write_text("s3cr3t-value")
    for status in (401, 403, 404, 500, 302):
        upstream = make(
            lambda r, s=status: httpx.Response(s, text="internal detail s3cr3t-value"),
            token_file=str(token),
        )
        with pytest.raises(UpstreamError) as exc:
            run(upstream.get, "/records")
        assert "s3cr3t-value" not in str(exc.value) and "internal detail" not in str(exc.value)


def test_redirects_are_not_followed():
    calls = []

    def handler(request):
        calls.append(str(request.url))
        return httpx.Response(302, headers={"Location": "https://elsewhere.example.net/"})

    with pytest.raises(UpstreamError, match="HTTP 302"):
        run(make(handler).get, "/records")
    assert calls == ["https://records.example.com/api/records"]


def test_large_answers_are_refused():
    upstream = make(lambda r: httpx.Response(200, content=b"x" * 2000), max_bytes=1000)
    with pytest.raises(UpstreamError, match="larger than 1000 bytes"):
        run(upstream.get, "/records")


def test_timeouts_and_network_errors_are_plain():
    def slow(request):
        raise httpx.ReadTimeout("slow", request=request)

    def down(request):
        raise httpx.ConnectError("refused", request=request)

    with pytest.raises(UpstreamError, match="did not answer in time"):
        run(make(slow).get, "/records")
    with pytest.raises(UpstreamError, match="could not be reached"):
        run(make(down).get, "/records")


def test_not_json_is_an_error():
    with pytest.raises(UpstreamError, match="JSON"):
        run(make(lambda r: httpx.Response(200, text="<html>")).get, "/records")


@pytest.mark.parametrize(
    "path", ["records", "//evil.example.net/x", "/a/../b", "/a?x=1", "/a#b", "/a\\b", "/./a"]
)
def test_paths_stay_under_the_base_url(path):
    with pytest.raises(ValueError):
        run(make(lambda r: httpx.Response(200, json={})).get, path)


@pytest.mark.parametrize(
    "url",
    [
        "http://records.example.com",
        "https://user:pw@records.example.com",
        "https://records.example.com/?key=1",
        "records.example.com",
    ],
)
def test_base_url_must_be_plain_https(url):
    with pytest.raises(ValueError):
        Upstream(url)


def test_http_is_allowed_for_localhost_only():
    assert Upstream("http://localhost:9000").base_url == "http://localhost:9000"


def test_no_base_url_means_not_connected():
    with pytest.raises(NotConnected):
        run(Upstream(None).get, "/records")


def test_send_is_refused_unless_writes_are_on():
    calls = []

    def handler(request):
        calls.append(request.method)
        return httpx.Response(204)

    with pytest.raises(UpstreamError, match="read-only"):
        run(make(handler).send, "POST", "/records/r1/notes", {"text": "x"})
    assert calls == []
    assert (
        run(make(handler, allow_writes=True).send, "POST", "/records/r1/notes", {"text": "x"})
        is None
    )
    assert calls == ["POST"]
    with pytest.raises(ValueError):
        run(make(handler, allow_writes=True).send, "GET", "/records")
