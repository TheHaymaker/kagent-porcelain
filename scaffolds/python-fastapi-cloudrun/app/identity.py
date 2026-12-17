"""Who is signed in, from Identity-Aware Proxy.

IAP authenticates every request before it reaches Cloud Run and adds:

- ``X-Goog-Authenticated-User-Email``: ``accounts.google.com:alice@example.com``
- ``X-Goog-IAP-JWT-Assertion``: a signed JWT for the same user.

On Cloud Run the app always verifies the signed JWT and ignores the plain
header, which anything able to reach the service could send. The JWT's
audience is ``IAP_AUDIENCE`` when set, otherwise this service's own
``/projects/<number>/locations/<region>/services/<service>``, read once from
the metadata server. If neither is available every request gets 401: the app
fails closed rather than trusting the header.

Off Cloud Run (``K_SERVICE`` unset), for local development and tests, the
plain header is accepted when ``IAP_AUDIENCE`` is unset, and
``LOCAL_DEV_USER`` stands in for IAP.
"""

from __future__ import annotations

import logging
import os
import urllib.request
from dataclasses import dataclass

from fastapi import HTTPException, Request

EMAIL_HEADER = "x-goog-authenticated-user-email"
JWT_HEADER = "x-goog-iap-jwt-assertion"
IAP_CERTS_URL = "https://www.gstatic.com/iap/verify/public_key"
IAP_ISSUER = "https://cloud.google.com/iap"
METADATA_REGION_URL = "http://metadata.google.internal/computeMetadata/v1/instance/region"

log = logging.getLogger(__name__)
_derived_audience: str | None = None


@dataclass(frozen=True)
class User:
    email: str

    @property
    def display_name(self) -> str:
        return self.email.split("@", 1)[0]


def parse_email_header(value: str | None) -> str | None:
    if not value:
        return None
    # "accounts.google.com:alice@example.com" -> "alice@example.com"
    email = value.split(":", 1)[1] if ":" in value else value
    email = email.strip()
    return email if "@" in email else None


def _metadata_region() -> str:
    # "projects/123456789/regions/europe-west1" (Cloud Run container contract).
    req = urllib.request.Request(METADATA_REGION_URL, headers={"Metadata-Flavor": "Google"})
    with urllib.request.urlopen(req, timeout=2) as resp:  # noqa: S310 - fixed metadata URL
        return resp.read().decode().strip()


def audience_from_region(region: str, service: str) -> str:
    parts = region.split("/")
    if len(parts) != 4 or parts[0] != "projects" or parts[2] != "regions" or not all(parts):
        raise ValueError(f"unexpected metadata region {region!r}")
    return f"/projects/{parts[1]}/locations/{parts[3]}/services/{service}"


def iap_audience() -> str | None:
    """The audience to verify, or None off Cloud Run with none configured."""
    global _derived_audience
    configured = os.environ.get("IAP_AUDIENCE")
    if configured:
        return configured
    service = os.environ.get("K_SERVICE")
    if not service:
        return None
    if _derived_audience is None:
        _derived_audience = audience_from_region(_metadata_region(), service)
    return _derived_audience


def _verify_jwt(token: str, audience: str) -> str:
    # Imported lazily so tests and local runs do not need network access.
    from google.auth.transport import requests as google_requests
    from google.oauth2 import id_token

    claims = id_token.verify_token(
        token, google_requests.Request(), audience=audience, certs_url=IAP_CERTS_URL
    )
    if claims.get("iss") != IAP_ISSUER:
        raise ValueError("IAP JWT has the wrong issuer")
    email = claims.get("email")
    if not email:
        raise ValueError("IAP JWT has no email claim")
    return email


def current_user(request: Request) -> User:
    """FastAPI dependency: the signed-in user, or 401."""
    try:
        audience = iap_audience()
    except Exception:  # noqa: BLE001 - no audience on Cloud Run means nobody is verified
        log.exception("IAP audience unknown: set IAP_AUDIENCE; refusing every request")
        raise HTTPException(status_code=401, detail="Sign-in could not be verified") from None
    if audience:
        token = request.headers.get(JWT_HEADER)
        if not token:
            raise HTTPException(status_code=401, detail="Sign-in required")
        try:
            return User(email=_verify_jwt(token, audience))
        except Exception as exc:  # noqa: BLE001 - any verification failure is a 401
            raise HTTPException(status_code=401, detail="Sign-in could not be verified") from exc

    # Only reached off Cloud Run with no IAP_AUDIENCE: local development.
    email = parse_email_header(request.headers.get(EMAIL_HEADER))
    if email:
        return User(email=email)

    local = os.environ.get("LOCAL_DEV_USER")
    if local:
        return User(email=local)

    raise HTTPException(status_code=401, detail="Sign-in required")
