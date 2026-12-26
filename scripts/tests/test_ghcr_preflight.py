"""Offline registry and event boundary tests."""
import base64
import contextlib
import importlib.util
import io
from pathlib import Path
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("preflight", ROOT / "scripts/ghcr-preflight.py")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)
ENV = dict(GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF="refs/heads/main",
           GITHUB_REPOSITORY="inferbraid/inferbraid", GITHUB_RUN_ATTEMPT="1",
           GITHUB_ACTOR="owner", GITHUB_TRIGGERING_ACTOR="owner", RELEASE_OWNER_ID="123",
           GITHUB_ACTOR_ID="123", VERSION="v1.0.0", GH_TOKEN="fake-secret")
OK = [(200, b'{"token":"fake-session"}'),
      (200, b'{"name":"inferbraid/inferbraid/core","tags":["other"]}'),
      (404, b'{"errors":[{"code":"MANIFEST_UNKNOWN"}]}')]


class Preflight(unittest.TestCase):
    def run_case(self, responses, expected, **changes):
        log = io.StringIO()
        with patch.object(check, "get", side_effect=responses) as request, \
                contextlib.redirect_stdout(log), contextlib.redirect_stderr(log):
            self.assertEqual(check.main({**ENV, **changes}), expected)
        for secret in ("fake-secret", "fake-session", "server-text",
                       base64.b64encode(b"owner:fake-secret").decode()):
            self.assertNotIn(secret, log.getvalue())
        return request.call_args_list

    def test_event(self):
        for key, value in dict(GITHUB_EVENT_NAME="push", GITHUB_REF="refs/tags/main",
                               GITHUB_REPOSITORY="fork/inferbraid", GITHUB_RUN_ATTEMPT="2",
                               RELEASE_OWNER_ID="", GITHUB_ACTOR_ID="124",
                               GITHUB_TRIGGERING_ACTOR="other", GH_TOKEN="").items():
            self.assertFalse(self.run_case([], 1, **{key: value}))
        for version in ("v1.0.0-rc.1", "v01.0.0", "v1.0.0\n", "../latest", "v1.0." + "9" * 124):
            self.assertFalse(self.run_case([], 1, VERSION=version))

    def test_read_only(self):
        with patch.object(check.http.client, "HTTPSConnection") as factory:
            response = factory.return_value.getresponse.return_value
            response.status = 302
            response.read.return_value = b"server-text"
            self.assertEqual(check.get(check.TOKEN, None), (302, b"server-text"))
            factory.assert_called_once_with("ghcr.io", timeout=20)
            call, = factory.return_value.request.call_args_list
            self.assertEqual(call.args, ("GET", check.TOKEN))
            self.assertNotIn("Authorization", call.kwargs["headers"])

    def test_independent_tokens(self):
        calls = self.run_case(OK + OK, 0)
        self.assertEqual(len(calls), 6)
        self.assertTrue(calls[0].args[1].startswith("Basic "))
        self.assertEqual(calls[3].args, (check.TOKEN, None))
        for i in (2, 5):
            self.assertEqual(calls[i].args, ("/v2/inferbraid/inferbraid/core/manifests/v1.0.0",
                                             "Bearer fake-session"))

    def test_restricted_registry(self):
        restricted = [(401, b"server-text")]
        self.run_case(OK + restricted, 0)
        self.run_case(OK + restricted, 1, VERSION="v1.0.1")
        self.run_case(OK + [(403, b"server-text")], 1)
        self.run_case(OK + OK[:1] + restricted, 1)
        self.run_case(restricted + restricted, 1)
        self.run_case(restricted + OK, 1)

    def test_uncertainty_and_conflicts(self):
        for failure in ([RuntimeError("server-text")],
                        [(200, b'{"token":"bad\\nheader"}')],
                        OK[:1] + [(403, b"server-text")],
                        OK[:1] + [(200, b'{"name":"wrong","tags":[]}')],
                        OK[:2] + [(200, b"server-text")],
                        OK[:2] + [(404, b'{"errors":[{"code":"NAME_UNKNOWN"}]}')],
                        OK[:2] + [(404, b"server-text")],
                        OK[:1] + [(200, OK[1][1].replace(b"other", b"v1.0.0"))] + OK[2:]):
            calls = self.run_case(failure + OK, 1)
            self.assertEqual(calls[len(failure)].args, (check.TOKEN, None))
            self.run_case(OK + failure, 1)


if __name__ == "__main__":
    unittest.main()
