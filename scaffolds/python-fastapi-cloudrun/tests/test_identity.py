import pytest
from fastapi import HTTPException
from starlette.requests import Request

from app import identity


def make_request(headers: dict[str, str]) -> Request:
    raw = [(k.lower().encode(), v.encode()) for k, v in headers.items()]
    return Request({"type": "http", "headers": raw})


@pytest.mark.parametrize(
    ("value", "expected"),
    [
        ("accounts.google.com:alice@example.com", "alice@example.com"),
        ("bob@example.com", "bob@example.com"),
        ("accounts.google.com:not-an-email", None),
        ("", None),
        (None, None),
    ],
)
def test_parse_email_header(value, expected):
    assert identity.parse_email_header(value) == expected


def test_jwt_required_when_audience_configured(monkeypatch):
    monkeypatch.setenv("IAP_AUDIENCE", "/projects/1/locations/europe-west1/services/app")
    # The plain email header alone is not enough once verification is on.
    request = make_request({"X-Goog-Authenticated-User-Email": "accounts.google.com:a@example.com"})
    with pytest.raises(HTTPException) as err:
        identity.current_user(request)
    assert err.value.status_code == 401


def test_verified_jwt_email_is_used(monkeypatch):
    monkeypatch.setenv("IAP_AUDIENCE", "aud")
    monkeypatch.setattr(identity, "_verify_jwt", lambda token, audience: "carol@example.com")
    request = make_request({"X-Goog-IAP-JWT-Assertion": "token"})
    assert identity.current_user(request).email == "carol@example.com"


def test_invalid_jwt_is_401(monkeypatch):
    monkeypatch.setenv("IAP_AUDIENCE", "aud")

    def reject(token, audience):
        raise ValueError("bad signature")

    monkeypatch.setattr(identity, "_verify_jwt", reject)
    with pytest.raises(HTTPException) as err:
        identity.current_user(make_request({"X-Goog-IAP-JWT-Assertion": "token"}))
    assert err.value.status_code == 401


@pytest.fixture
def on_cloud_run(monkeypatch):
    """K_SERVICE set, with a fake metadata server; returns the call counter."""
    calls = []

    def region():
        calls.append(1)
        return "projects/123456/regions/europe-west1"

    monkeypatch.setenv("K_SERVICE", "workbench-app")
    monkeypatch.setattr(identity, "_metadata_region", region)
    monkeypatch.setattr(identity, "_derived_audience", None)
    return calls


def test_local_dev_user_only_off_cloud_run(monkeypatch, on_cloud_run):
    monkeypatch.delenv("K_SERVICE")
    monkeypatch.setenv("LOCAL_DEV_USER", "dev@example.com")
    assert identity.current_user(make_request({})).email == "dev@example.com"
    monkeypatch.setenv("K_SERVICE", "workbench-app")
    with pytest.raises(HTTPException):
        identity.current_user(make_request({}))


def test_plain_header_is_refused_on_cloud_run(on_cloud_run):
    # Without IAP_AUDIENCE the app still verifies the JWT on Cloud Run, so a
    # caller who reaches the service some other way can't name a user.
    request = make_request({"X-Goog-Authenticated-User-Email": "accounts.google.com:a@example.com"})
    with pytest.raises(HTTPException) as err:
        identity.current_user(request)
    assert err.value.status_code == 401


def test_audience_is_derived_on_cloud_run(monkeypatch, on_cloud_run):
    seen = []

    def verify(token, audience):
        seen.append(audience)
        return "dana@example.com"

    monkeypatch.setattr(identity, "_verify_jwt", verify)
    for _ in range(2):
        user = identity.current_user(make_request({"X-Goog-IAP-JWT-Assertion": "token"}))
        assert user.email == "dana@example.com"
    assert seen == ["/projects/123456/locations/europe-west1/services/workbench-app"] * 2
    assert len(on_cloud_run) == 1  # the metadata server is asked once


def test_configured_audience_wins_on_cloud_run(monkeypatch, on_cloud_run):
    monkeypatch.setenv("IAP_AUDIENCE", "/projects/9/locations/us-central1/services/other")
    assert identity.iap_audience() == "/projects/9/locations/us-central1/services/other"
    assert on_cloud_run == []


def test_no_metadata_on_cloud_run_fails_closed(monkeypatch, on_cloud_run):
    def unreachable():
        raise OSError("no metadata server")

    monkeypatch.setattr(identity, "_metadata_region", unreachable)
    monkeypatch.setattr(identity, "_verify_jwt", lambda token, audience: "eve@example.com")
    request = make_request(
        {
            "X-Goog-IAP-JWT-Assertion": "token",
            "X-Goog-Authenticated-User-Email": "accounts.google.com:eve@example.com",
        }
    )
    with pytest.raises(HTTPException) as err:
        identity.current_user(request)
    assert err.value.status_code == 401


@pytest.mark.parametrize("region", ["", "projects/1/zones/x", "projects//regions/x", "a/b/c/d/e"])
def test_bad_metadata_region_is_refused(region):
    with pytest.raises(ValueError):
        identity.audience_from_region(region, "svc")


def test_wrong_issuer_is_refused(monkeypatch):
    import google.oauth2.id_token as id_token

    monkeypatch.setattr(
        id_token,
        "verify_token",
        lambda *a, **k: {"iss": "https://accounts.google.com", "email": "x@example.com"},
    )
    with pytest.raises(ValueError):
        identity._verify_jwt("token", "aud")
