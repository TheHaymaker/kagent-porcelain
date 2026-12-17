import pytest

from app import identity


@pytest.fixture(autouse=True)
def _clean(monkeypatch):
    for name in ("IAP_AUDIENCE", "K_SERVICE", "LOCAL_DEV_USER"):
        monkeypatch.delenv(name, raising=False)


def test_email_from_iap_header():
    headers = {"X-Goog-Authenticated-User-Email": "accounts.google.com:ann@example.com"}
    assert identity.user_email(headers) == "ann@example.com"


def test_lowercase_header_names_work():
    headers = {"x-goog-authenticated-user-email": "accounts.google.com:ann@example.com"}
    assert identity.user_email(headers) == "ann@example.com"


def test_jwt_is_required_when_audience_set(monkeypatch):
    monkeypatch.setenv("IAP_AUDIENCE", "aud")
    with pytest.raises(identity.NotSignedIn):
        identity.user_email({"X-Goog-Authenticated-User-Email": "accounts.google.com:a@b.c"})
    monkeypatch.setattr(identity, "_verify_jwt", lambda token, audience: "v@example.com")
    assert identity.user_email({"X-Goog-IAP-JWT-Assertion": "t"}) == "v@example.com"


@pytest.fixture
def on_cloud_run(monkeypatch):
    monkeypatch.setenv("K_SERVICE", "svc")
    monkeypatch.setattr(identity, "_metadata_region", lambda: "projects/42/regions/europe-west1")
    monkeypatch.setattr(identity, "_derived_audience", None)


def test_local_dev_user_never_on_cloud_run(monkeypatch, on_cloud_run):
    monkeypatch.delenv("K_SERVICE")
    monkeypatch.setenv("LOCAL_DEV_USER", "dev@example.com")
    assert identity.user_email({}) == "dev@example.com"
    monkeypatch.setenv("K_SERVICE", "svc")
    with pytest.raises(identity.NotSignedIn):
        identity.user_email({})


def test_plain_header_refused_on_cloud_run(on_cloud_run):
    headers = {"X-Goog-Authenticated-User-Email": "accounts.google.com:ann@example.com"}
    with pytest.raises(identity.NotSignedIn):
        identity.user_email(headers)


def test_audience_derived_on_cloud_run(monkeypatch, on_cloud_run):
    seen = []
    monkeypatch.setattr(
        identity, "_verify_jwt", lambda token, audience: seen.append(audience) or "v@example.com"
    )
    assert identity.user_email({"X-Goog-IAP-JWT-Assertion": "t"}) == "v@example.com"
    assert seen == ["/projects/42/locations/europe-west1/services/svc"]


def test_no_metadata_on_cloud_run_fails_closed(monkeypatch, on_cloud_run):
    def unreachable():
        raise OSError("no metadata server")

    monkeypatch.setattr(identity, "_metadata_region", unreachable)
    monkeypatch.setattr(identity, "_verify_jwt", lambda token, audience: "v@example.com")
    with pytest.raises(identity.NotSignedIn):
        identity.user_email({"X-Goog-IAP-JWT-Assertion": "t"})
