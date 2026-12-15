"""Workbench image guard: a LiteLLM call hook that keeps image spend capped.

Image models bill per image, so they sit behind a hard monthly cap (plan
P0.14, Brett, 15 Dec 2026): a LiteLLM team ``image-spend`` with
``max_budget`` 20 and ``budget_duration`` 1mo. The team, its spend and its
reset date live in the gateway's PostgreSQL, so a gateway restart does not
reset the cap (the model-level ``max_budget`` in ``litellm_params`` counts in
memory without Redis, so it is not used).

LiteLLM lets a key with no ``models`` list call every alias, and crews' and
Workbench's own keys are minted in more than one place. Rather than rely on
every key carrying a list, this hook refuses an image alias for every key
that is not under the team, before the call reaches Vertex AI. For keys
under the team it also:

- allows only image generation (``/v1/images/generations``), one image per
  call, so each call costs one image's pinned price;
- refuses a call that would take the team past its budget, counting the
  call's own price first (LiteLLM's own check only refuses once spend has
  reached the budget, so the last image could cross it);
- counts the images it let through in the last few minutes on top of the
  spend the key reports, because that spend is read from a cache and the
  database is written in batches, so it can lag a minute or two behind. It
  may refuse an image a little early near the cap, never late. The tally is
  in memory, which is right for the deployed gateway (one replica, one
  worker: deploy/gateway);
- refuses when the team has no budget at all (fail closed).

A refusal is HTTP 400 with ``budget_exceeded`` in the message when the cap
is the reason, as LiteLLM's own budget errors are, and HTTP 403 otherwise.

It also hides image aliases from ``/v1/models`` for keys outside the team,
so no model picker offers them.

Configuration (environment):
    WORKBENCH_IMAGE_MODELS       comma-separated aliases, default gemini-nano-banana-3
    WORKBENCH_IMAGE_TEAM         the team's ID, default image-spend
    WORKBENCH_IMAGE_PROOF_TEAM   a second team allowed the same calls, default
                                 image-spend-proof: up.sh image-spend-check makes it
                                 with a $0.05 budget, proves the cap refuses its
                                 second image, and deletes it
    WORKBENCH_IMAGE_PRICE_USD    one image's price, default 0.034 (as pinned in
                                 litellm-config.yaml's model_info)

Load it from the LiteLLM config beside workbench_usage.py:
    litellm_settings:
      callbacks: [workbench_usage.usage_reporter, workbench_images.image_guard]
"""

from __future__ import annotations

import logging
import os
import time
from collections import deque
from typing import Any, Iterable, Sequence

try:  # LiteLLM and FastAPI are in the gateway image; the unit tests run without them.
    from litellm.integrations.custom_logger import CustomLogger
except ImportError:  # pragma: no cover - exercised only outside the gateway
    CustomLogger = object  # type: ignore[misc,assignment]

try:
    from fastapi import HTTPException
except ImportError:  # pragma: no cover - exercised only outside the gateway

    class HTTPException(Exception):  # type: ignore[no-redef]
        def __init__(self, status_code: int, detail: Any = None) -> None:
            super().__init__(detail)
            self.status_code = status_code
            self.detail = detail


log = logging.getLogger("workbench_images")

DEFAULT_MODELS = "gemini-nano-banana-3"
DEFAULT_TEAM = "image-spend"
DEFAULT_PROOF_TEAM = "image-spend-proof"
DEFAULT_PRICE_USD = 0.034
# How long an image let through counts on top of the reported spend: longer
# than the key cache's TTL plus the database's batch writes.
RESERVE_SECONDS = 180.0
# LiteLLM's names for an image generation call, sync and async.
IMAGE_CALL_TYPES = {"image_generation", "aimage_generation"}


def _get(obj: Any, key: str, default: Any = None) -> Any:
    if isinstance(obj, dict):
        return obj.get(key, default)
    return getattr(obj, key, default)


def _float(v: Any) -> float | None:
    if v is None or v == "":
        return None
    try:
        return float(v)
    except (TypeError, ValueError):
        return None


def _call_type(call_type: Any) -> str:
    # LiteLLM passes a string or a CallTypes enum.
    return str(_get(call_type, "value", call_type) or "")


def _split(value: str) -> frozenset[str]:
    return frozenset(m.strip() for m in value.split(",") if m.strip())


class ImageGuard(CustomLogger):  # type: ignore[misc,valid-type]
    """Refuses image aliases outside the image-spend team and past its budget."""

    def __init__(self, models: Iterable[str] = (DEFAULT_MODELS,), team: str = DEFAULT_TEAM,
                 price_usd: float = DEFAULT_PRICE_USD, proof_team: str = DEFAULT_PROOF_TEAM,
                 clock=time.monotonic) -> None:
        if CustomLogger is not object:
            super().__init__()
        self._clock = clock
        self._recent: dict[str, deque] = {}
        self.models = frozenset(models)
        self.team = team
        self.teams = frozenset(t for t in (team, proof_team) if t)
        self.price_usd = price_usd

    def __repr__(self) -> str:
        return (f"ImageGuard(models={sorted(self.models)!r}, teams={sorted(self.teams)!r}, "
                f"price_usd={self.price_usd})")

    @classmethod
    def from_env(cls) -> "ImageGuard":
        models = _split(os.environ.get("WORKBENCH_IMAGE_MODELS") or DEFAULT_MODELS)
        team = (os.environ.get("WORKBENCH_IMAGE_TEAM") or DEFAULT_TEAM).strip()
        proof = (os.environ.get("WORKBENCH_IMAGE_PROOF_TEAM") or DEFAULT_PROOF_TEAM).strip()
        price = _float(os.environ.get("WORKBENCH_IMAGE_PRICE_USD"))
        if price is None or price <= 0:
            price = DEFAULT_PRICE_USD
        return cls(models, team, price, proof)

    def is_image_model(self, model: Any) -> bool:
        return isinstance(model, str) and model in self.models

    def check(self, key: Any, data: dict, call_type: Any) -> None:
        """Raises HTTPException when the call may not go ahead; returns otherwise."""
        model = data.get("model")
        if not self.is_image_model(model):
            return
        alias = _get(key, "key_alias") or "(no alias)"
        team = _get(key, "team_id")
        if team not in self.teams:
            log.warning("workbench images: refused %s for key %s: not under team %s", model, alias, self.team)
            raise HTTPException(status_code=403, detail={
                "error": f"{model} is an image model: only keys under the {self.team} team may call it"})
        if _call_type(call_type) not in IMAGE_CALL_TYPES:
            raise HTTPException(status_code=403, detail={
                "error": f"{model} is called only through /v1/images/generations, one image at a time"})
        n = data.get("n")
        if n not in (None, 1, "1"):
            raise HTTPException(status_code=400, detail={"error": f"{model}: one image per call (n=1)"})
        budget = _float(_get(key, "team_max_budget"))
        now = self._clock()
        recent = self._recent.setdefault(team, deque())
        while recent and now - recent[0] > RESERVE_SECONDS:
            recent.popleft()
        spent = (_float(_get(key, "team_spend")) or 0.0) + self.price_usd * len(recent)
        if budget is None:
            log.error("workbench images: team %s has no max_budget; refusing %s", team, model)
            raise HTTPException(status_code=403, detail={
                "error": f"the {team} team has no budget, so image calls are refused"})
        if spent + self.price_usd > budget + 1e-9:
            log.warning("workbench images: team %s budget spent ($%.3f of $%.2f); refused key %s",
                        team, spent, budget, alias)
            raise HTTPException(status_code=400, detail={
                "error": f"budget_exceeded: the {team} team has spent ${spent:.2f} of its "
                         f"${budget:.2f} image budget, and one more image costs ${self.price_usd:.3f}",
                "type": "budget_exceeded"})
        recent.append(now)

    # LiteLLM proxy hooks.
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):  # noqa: D102
        self.check(user_api_key_dict, data, call_type)
        return data

    async def async_filter_listed_models(self, user_api_key_dict, model_names: Sequence[str]) -> Sequence[str]:  # noqa: D102
        if _get(user_api_key_dict, "team_id") in self.teams:
            return model_names
        return [m for m in model_names if not self.is_image_model(m)]


# The instance LiteLLM loads (litellm_settings.callbacks).
image_guard = ImageGuard.from_env()
