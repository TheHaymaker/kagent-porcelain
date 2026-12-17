"""Who is signed in, from Identity-Aware Proxy (see IAM.md).

Streamlit exposes the request headers of the session's initial request through
``st.context.headers``. IAP adds ``X-Goog-Authenticated-User-Email`` and the
signed ``X-Goog-IAP-JWT-Assertion``.

On Cloud Run the JWT is always verified and the plain header ignored. The
audience is ``IAP_AUDIENCE`` when set, otherwise this service's own
``/projects/<number>/locations/<region>/services/<service>`` from the metadata
server; with neither, nobody is signed in (fail closed). Off Cloud Run, for
local runs and tests, the plain header and ``LOCAL_DEV_USER`` are accepted
unless ``IAP_AUDIENCE`` is set.
"""

from __future__ import annotations

import logging
import os
import urllib.request
from collections.abc import Mapping

EMAIL_HEADER = "X-Goog-Authenticated-User-Email"
JWT_HEADER = "X-Goog-IAP-JWT-Assertion"
IAP_CERTS_URL = "https://www.gstatic.com/iap/verify/public_key"
IAP_ISSUER = "https://cloud.google.com/iap"
METADATA_REGION_URL = "http://metadata.google.internal/computeMetadata/v1/instance/region"

log = logging.getLogger(__name__)
_derived_audience: str | None = None


class NotSignedIn(Exception):
    pass


def parse_email_header(value: str | None) -> str | None:
    if not value:
        return None
    email = (value.split(":", 1)[1] if ":" in value else value).strip()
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


def _get(headers: Mapping[str, str], name: str) -> str | None:
    # st.context.headers is case-insensitive; plain dicts in tests may not be.
    value = headers.get(name)
    if value is None:
        value = headers.get(name.lower())
    return value


def user_email(headers: Mapping[str, str]) -> str:
    try:
        audience = iap_audience()
    except Exception as exc:  # no audience on Cloud Run means nobody is verified
        log.exception("IAP audience unknown: set IAP_AUDIENCE; refusing every session")
        raise NotSignedIn("IAP audience unknown") from exc
    if audience:
        token = _get(headers, JWT_HEADER)
        if not token:
            raise NotSignedIn("missing IAP assertion")
        try:
            return _verify_jwt(token, audience)
        except Exception as exc:  # any verification failure means not signed in
            raise NotSignedIn("IAP assertion could not be verified") from exc

    email = parse_email_header(_get(headers, EMAIL_HEADER))
    if email:
        return email
    # Only reached off Cloud Run with no IAP_AUDIENCE: local runs.
    local = os.environ.get("LOCAL_DEV_USER")
    if local:
        return local
    raise NotSignedIn("no IAP identity")
