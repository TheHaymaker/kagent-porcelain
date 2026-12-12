"""Unit tests for the Workbench usage reporter. No network, no LiteLLM:

    cd agents/model-gateway && python3 -m unittest -v
"""

import io
import json
import logging
import os
import tempfile
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

import workbench_usage as wu

HERE = Path(__file__).resolve().parent
VECTOR = json.loads((HERE / "testdata" / "usage-signature-vector.json").read_text())
SECRET = b"s3cr3t-never-logged"


class FakeResponse:
    def __init__(self, status):
        self.status = status

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    def getcode(self):
        return self.status


class FakeOpener:
    """Answers each post with the next outcome: an int status or an exception."""

    def __init__(self, *outcomes):
        self.outcomes = list(outcomes)
        self.requests = []

    def __call__(self, req, timeout=None):
        self.requests.append(req)
        out = self.outcomes.pop(0) if self.outcomes else 204
        if isinstance(out, Exception):
            raise out
        if out >= 400:
            raise urllib.error.HTTPError(req.full_url, out, "x", {}, io.BytesIO(b""))
        return FakeResponse(out)


def litellm_kwargs(**over):
    """A trimmed version of what LiteLLM passes a success callback."""
    slo = {
        "id": "chatcmpl-123",
        "model": "vertex_ai/claude-opus-5-5",
        "model_group": "claude-opus-5-5",
        "prompt_tokens": 1000,
        "completion_tokens": 250,
        "response_cost": 0.018753,
        "endTime": 1796292000.5,
        "request_tags": ["session:ctx-9", "app:app_1", "crew:someone-elses-crew", "person:mallory"],
        "metadata": {
            "user_api_key_alias": "crew:payments",
            "user_api_key_metadata": {"crew_id": "crew_payments", "bot_id": "bot_reviewer"},
        },
    }
    slo.update(over)
    return {"standard_logging_object": slo, "litellm_call_id": "call-1", "model": "vertex_ai/claude-opus-5-5"}


class SignatureTest(unittest.TestCase):
    def test_shared_vector(self):
        # The same vector the Go hook handler test verifies.
        body = wu.encode(VECTOR["payload"])
        self.assertEqual(body.decode("utf-8"), VECTOR["body"])
        self.assertEqual(wu.sign(VECTOR["secret"].encode(), body), VECTOR["signature"])

    def test_sent_body_is_the_signed_body(self):
        opener = FakeOpener(204)
        r = wu.UsageReporter("http://wb/hooks/usage", SECRET, opener=opener, sleep=lambda s: None)
        self.assertTrue(r.send(VECTOR["payload"]))
        req = opener.requests[0]
        self.assertEqual(req.get_method(), "POST")
        self.assertEqual(req.data.decode("utf-8"), VECTOR["body"])
        self.assertEqual(req.get_header("X-workbench-signature"), wu.sign(SECRET, req.data))


class BuildReportTest(unittest.TestCase):
    def test_from_standard_logging_object(self):
        r = wu.build_report(litellm_kwargs())
        self.assertEqual(r["model"], "claude-opus-5-5")
        self.assertEqual((r["inputTokens"], r["outputTokens"]), (1000, 250))
        self.assertEqual(r["costMicros"], 18753)
        self.assertEqual(r["requestId"], "chatcmpl-123")
        self.assertEqual(r["time"], "2026-12-03T10:00:00.500000Z")
        self.assertEqual((r["sessionId"], r["appId"]), ("ctx-9", "app_1"))

    def test_crew_and_person_come_only_from_the_key(self):
        r = wu.build_report(litellm_kwargs())
        self.assertEqual((r["crewId"], r["botId"]), ("crew_payments", "bot_reviewer"))
        self.assertEqual(r["personId"], "", "a request tag must not name who pays")
        alias_only = litellm_kwargs(metadata={"user_api_key_alias": "crew:ops"})
        self.assertEqual(wu.build_report(alias_only)["crewId"], "ops")
        no_key = litellm_kwargs(metadata={})
        self.assertEqual(wu.build_report(no_key)["crewId"], "")

    def test_falls_back_to_litellm_params_and_usage(self):
        kwargs = {"litellm_call_id": "call-7", "model": "claude-opus-5-5", "response_cost": 0.001,
                  "litellm_params": {"metadata": {"user_api_key_metadata": {"person_id": "alice"},
                                                  "requester_metadata": {"workbench_session_id": "ctx-2"}}}}
        r = wu.build_report(kwargs, {"usage": {"prompt_tokens": 3, "completion_tokens": 4}})
        self.assertEqual((r["requestId"], r["personId"], r["sessionId"]), ("call-7", "alice", "ctx-2"))
        self.assertEqual((r["inputTokens"], r["outputTokens"], r["costMicros"]), (3, 4, 1000))
        self.assertTrue(r["time"].endswith("Z"))

    def test_key_alias_is_reported_for_logs(self):
        self.assertEqual(wu.build_report(litellm_kwargs())["keyAlias"], "crew:payments")
        self.assertEqual(wu.build_report(litellm_kwargs(metadata={}))["keyAlias"], "")

    def test_nothing_to_report(self):
        self.assertIsNone(wu.build_report({}))


class DeliveryTest(unittest.TestCase):
    def reporter(self, opener, **kw):
        self.sleeps = []
        return wu.UsageReporter("http://wb/hooks/usage", SECRET, opener=opener, sleep=self.sleeps.append, **kw)

    def test_retries_transient_failures_with_backoff(self):
        opener = FakeOpener(urllib.error.URLError("refused"), 503, 429, 204)
        r = self.reporter(opener, base_delay=1.0, max_delay=3.0)
        with self.assertLogs("workbench_usage", level="WARNING"):
            self.assertTrue(r.send([{"requestId": "a"}]))
        self.assertEqual(len(opener.requests), 4)
        self.assertEqual(len(self.sleeps), 3)
        for got, cap in zip(self.sleeps, [1.0, 2.0, 3.0]):
            self.assertTrue(cap / 2 <= got <= cap, (got, cap))
        bodies = {req.data for req in opener.requests}
        self.assertEqual(len(bodies), 1, "a retry re-sends the same body, so requestId dedupes it")

    def test_gives_up_after_max_attempts(self):
        opener = FakeOpener(*([500] * 10))
        r = self.reporter(opener, max_attempts=3)
        with self.assertLogs("workbench_usage", level="ERROR"):
            self.assertFalse(r.send([{"requestId": "a"}]))
        self.assertEqual(len(opener.requests), 3)

    def test_does_not_retry_a_refusal(self):
        for status in (400, 401):
            opener = FakeOpener(status, 204)
            r = self.reporter(opener)
            with self.assertLogs("workbench_usage", level="WARNING"):
                self.assertFalse(r.send([{"requestId": "a"}]))
            self.assertEqual(len(opener.requests), 1)

    def test_refusal_names_the_keys(self):
        r = self.reporter(FakeOpener(400))
        with self.assertLogs("workbench_usage", level="WARNING") as logs:
            r.send([{"requestId": "a", "keyAlias": "workbench:lessons"}, {"requestId": "b"}])
        self.assertIn("keys: (no alias), workbench:lessons", "\n".join(logs.output))

    def test_no_secret_in_logs(self):
        opener = FakeOpener(urllib.error.URLError("boom " + SECRET.decode()), 401)
        r = self.reporter(opener)
        with self.assertLogs("workbench_usage", level="DEBUG") as logs:
            r.send([{"requestId": "a"}])
        text = "\n".join(logs.output) + repr(r)
        self.assertNotIn(SECRET.decode(), text)
        self.assertNotIn("sha256=", text)
        self.assertNotIn("requestId", text)

    def test_background_batches(self):
        opener = FakeOpener()
        r = self.reporter(opener, batch_size=10, flush_interval=0.05)
        for i in range(3):
            r.report(litellm_kwargs(id=f"chatcmpl-{i}"))
        self.assertTrue(r.flush(timeout=5))
        sent = [rep["requestId"] for req in opener.requests for rep in json.loads(req.data)]
        self.assertEqual(sent, ["chatcmpl-0", "chatcmpl-1", "chatcmpl-2"])

    def test_disabled_without_secret(self):
        opener = FakeOpener()
        r = wu.UsageReporter("http://wb/hooks/usage", b"", opener=opener)
        with self.assertLogs("workbench_usage", level="WARNING"):
            r.report(litellm_kwargs())
        r.report(litellm_kwargs())
        self.assertEqual(opener.requests, [])

    def test_malformed_payload_never_raises(self):
        r = self.reporter(FakeOpener())
        with self.assertLogs("workbench_usage", level="ERROR"):
            r.report({"standard_logging_object": {"id": "x", "model": "m", "response_cost": "lots"}})

    def test_from_env_reads_secret_file(self):
        with tempfile.NamedTemporaryFile("wb", delete=False) as f:
            f.write(SECRET + b"\n")
        try:
            with mock.patch.dict(os.environ, {"WORKBENCH_USAGE_SECRET_FILE": f.name, "WORKBENCH_USAGE_URL": "http://x/hooks/usage"}):
                r = wu.UsageReporter.from_env()
            self.assertTrue(r.enabled)
            self.assertEqual(r.url, "http://x/hooks/usage")
            self.assertNotIn(SECRET.decode(), repr(r))
        finally:
            os.unlink(f.name)


if __name__ == "__main__":
    logging.basicConfig()
    unittest.main()
