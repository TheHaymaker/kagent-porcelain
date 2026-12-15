"""Unit tests for the Workbench image guard. No network, no LiteLLM:

    cd agents/model-gateway && python3 -m unittest -v
"""

import asyncio
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

import yaml

import workbench_images as wi

HERE = Path(__file__).resolve().parent
MODEL = "gemini-nano-banana-3"


def key(**over):
    """What LiteLLM passes as user_api_key_dict, trimmed to what the guard reads."""
    fields = {"key_alias": "workbench:designer-images", "team_id": "image-spend",
              "team_spend": 0.0, "team_max_budget": 20.0}
    fields.update(over)
    return SimpleNamespace(**fields)


def run(guard, k, data, call_type="aimage_generation"):
    return asyncio.run(guard.async_pre_call_hook(k, None, data, call_type))


class ImageGuardTest(unittest.TestCase):
    def setUp(self):
        self.guard = wi.ImageGuard([MODEL], "image-spend", 0.034)

    def refused(self, k, data, call_type="aimage_generation", guard=None):
        with self.assertRaises(wi.HTTPException) as cm:
            run(guard or self.guard, k, data, call_type)
        return cm.exception

    def test_other_models_pass_for_any_key(self):
        crew = key(key_alias="crew:payments", team_id=None, team_max_budget=None)
        data = {"model": "gemini-3.8-flash", "messages": []}
        self.assertIs(run(self.guard, crew, data, "acompletion"), data)

    def test_team_key_makes_one_image(self):
        data = {"model": MODEL, "prompt": "a login screen", "n": 1}
        self.assertIs(run(self.guard, key(), data), data)

    def test_key_outside_the_team_is_refused(self):
        # A crew key, the platform agents' key, and a key with no models
        # list and no team (LiteLLM lets those call every alias).
        for k in (key(key_alias="crew:payments", team_id="crew-team"),
                  key(key_alias="workbench-agents", team_id=None),
                  key(key_alias=None, team_id=None, team_max_budget=None)):
            err = self.refused(k, {"model": MODEL, "prompt": "x"})
            self.assertEqual(err.status_code, 403)
            self.assertIn("image-spend", err.detail["error"])

    def test_chat_completions_on_the_image_model_are_refused(self):
        err = self.refused(key(), {"model": MODEL, "messages": [{"role": "user", "content": "draw"}]}, "acompletion")
        self.assertEqual(err.status_code, 403)

    def test_call_type_enum_is_read(self):
        enum_like = SimpleNamespace(value="aimage_generation")
        data = {"model": MODEL, "prompt": "x"}
        self.assertIs(run(self.guard, key(), data, enum_like), data)

    def test_more_than_one_image_is_refused(self):
        err = self.refused(key(), {"model": MODEL, "prompt": "x", "n": 4})
        self.assertEqual(err.status_code, 400)

    def test_budget_counts_this_image_first(self):
        # $19.97 spent: one more $0.034 image would make $20.004, over $20.
        err = self.refused(key(team_spend=19.97), {"model": MODEL, "prompt": "x"})
        self.assertEqual(err.status_code, 400)
        self.assertIn("budget_exceeded", err.detail["error"])
        self.assertEqual(err.detail["type"], "budget_exceeded")
        # $19.966 spent: exactly $20.000 after this image, so it goes ahead.
        data = {"model": MODEL, "prompt": "x"}
        self.assertIs(run(self.guard, key(team_spend=19.966), data), data)

    def test_proof_team_of_five_cents_gets_one_image(self):
        # The deployer's proof (P0.14): a $0.05 team makes one image and is
        # refused its second with budget_exceeded.
        data = {"model": MODEL, "prompt": "x"}
        proof = dict(key_alias="workbench:image-spend-proof", team_id="image-spend-proof")
        self.assertIs(run(self.guard, key(team_spend=0.0, team_max_budget=0.05, **proof), data), data)
        err = self.refused(key(team_spend=0.034, team_max_budget=0.05, **proof), data)
        self.assertEqual(err.status_code, 400)
        self.assertIn("budget_exceeded", err.detail["error"])

    def test_images_let_through_count_until_the_spend_catches_up(self):
        # The key's spend lags; the guard counts its own recent images on top.
        clock = [1000.0]
        g = wi.ImageGuard(price_usd=0.034, clock=lambda: clock[0])
        data = {"model": MODEL, "prompt": "x"}
        proof = dict(team_id="image-spend-proof", team_max_budget=0.05, team_spend=0.0)
        self.assertIs(run(g, key(**proof), data), data)
        err = self.refused(key(**proof), data, guard=g)  # spend still reads $0
        self.assertIn("budget_exceeded", err.detail["error"])
        clock[0] += wi.RESERVE_SECONDS + 1  # by now the reported spend has it
        self.assertIs(run(g, key(**proof), data), data)

    def test_teams_are_counted_apart(self):
        g = wi.ImageGuard(price_usd=0.034, clock=lambda: 0.0)
        data = {"model": MODEL, "prompt": "x"}
        run(g, key(team_id="image-spend-proof", team_max_budget=0.05), data)
        self.assertIs(run(g, key(team_spend=19.9), data), data)

    def test_team_without_budget_is_refused(self):
        err = self.refused(key(team_max_budget=None), {"model": MODEL, "prompt": "x"})
        self.assertEqual(err.status_code, 403)

    def test_listing_hides_image_models_outside_the_team(self):
        names = ["gemini-3.8-flash", MODEL]
        out = asyncio.run(self.guard.async_filter_listed_models(key(team_id=None), names))
        self.assertEqual(list(out), ["gemini-3.8-flash"])
        out = asyncio.run(self.guard.async_filter_listed_models(key(), names))
        self.assertEqual(list(out), names)

    def test_from_env(self):
        with mock.patch.dict("os.environ", {"WORKBENCH_IMAGE_MODELS": "a, b", "WORKBENCH_IMAGE_TEAM": "t",
                                            "WORKBENCH_IMAGE_PRICE_USD": "0.05"}):
            g = wi.ImageGuard.from_env()
        self.assertEqual((g.models, g.team, g.price_usd), (frozenset({"a", "b"}), "t", 0.05))
        with mock.patch.dict("os.environ", {"WORKBENCH_IMAGE_PRICE_USD": "nonsense"}, clear=True):
            g = wi.ImageGuard.from_env()
        self.assertEqual((g.models, g.team, g.price_usd), (frozenset({MODEL}), "image-spend", 0.034))
        self.assertEqual(g.teams, frozenset({"image-spend", "image-spend-proof"}))


class ConfigTest(unittest.TestCase):
    """litellm-config.yaml loads the guard and pins the alias's price."""

    def setUp(self):
        self.config = yaml.safe_load((HERE / "litellm-config.yaml").read_text())

    def test_guard_is_loaded(self):
        callbacks = self.config["litellm_settings"]["callbacks"]
        self.assertIn("workbench_images.image_guard", callbacks)
        self.assertIn("workbench_usage.usage_reporter", callbacks)

    def test_every_guarded_alias_is_served_and_priced_per_image(self):
        models = {m["model_name"]: m for m in self.config["model_list"]}
        for alias in wi.image_guard.models:
            self.assertIn(alias, models, f"{alias} is guarded but not served")
            info = models[alias].get("model_info") or {}
            self.assertEqual(info.get("mode"), "image_generation")
            self.assertEqual(info.get("output_cost_per_image"), wi.image_guard.price_usd)
            self.assertNotIn("max_budget", models[alias]["litellm_params"],
                             "a model-level budget counts in memory and resets on restart: use the team")

    def test_image_models_are_not_on_the_organisation_list(self):
        # deploy/model/models.yaml is offered to every crew's bots.
        names = {m["name"] for m in yaml.safe_load((HERE / "../../deploy/model/models.yaml").read_text())["models"]}
        self.assertFalse(names & wi.image_guard.models)

    def test_guard_ships_in_the_config_map(self):
        kust = yaml.safe_load((HERE / "kustomization.yaml").read_text())
        files = kust["configMapGenerator"][0]["files"]
        self.assertIn("workbench_images.py", files)


if __name__ == "__main__":
    unittest.main()
