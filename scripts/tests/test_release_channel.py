"""Offline push and replay tests. No GitHub credentials or Docker required."""
import hashlib
import importlib.util
from contextlib import chdir
from unittest.mock import patch
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SCRIPTS = ROOT / "scripts"
ALPHA = "v0.1.0-alpha.2"


class ReleaseTests(unittest.TestCase):
    def channel(self, version, **changes):
        env = dict(os.environ, GITHUB_REF_NAME=version, GITHUB_REF="refs/tags/" + version,
                   TAG_CREATED="true", TAG_FORCED="false", TAG_DELETED="false")
        env.update(changes)
        return subprocess.check_output([SCRIPTS / "release-channel.sh"], env=env, text=True)

    def test_events(self):
        final = "v10.20.0"
        self.assertEqual(self.channel(final), "publish=true\n")
        for event in (dict(TAG_DELETED="true"), dict(TAG_CREATED="false"),
                      dict(TAG_FORCED="true"), dict(GITHUB_REF="refs/heads/v10.20.0")):
            self.assertEqual(self.channel(final, **event), "publish=false\n")
        for version in (ALPHA, "v1.0.0-beta.1", "v2.1.0-rc.1", "v1.2.3+build",
                        "v01.0.0", "v1", "vlatest", "v1.2.3alpha", "v1.2.3-"):
            for _ in range(2):
                self.assertEqual(self.channel(version), "publish=false\n", version)

    def test_write_boundary(self):
        workflow = (ROOT / ".github/workflows/release.yml").read_text()
        read, write = workflow.split("\n  publish:\n")
        self.assertNotIn(": write", read)
        self.assertIn('run: ./scripts/release-channel.sh >> "$GITHUB_OUTPUT"', read)
        self.assertIn("publish: ${{ steps.channel.outputs.publish }}", read)
        self.assertIn("github.run_attempt == 1", write)
        self.assertIn("github.actor_id == vars.RELEASE_OWNER_ID", write)
        self.assertIn("github.ref_protected", write)
        self.assertIn("python3 scripts/publish-core.py", write)
        self.assertNotRegex(write, r"npm ci|docker build|push: true|make artifacts")
        self.assertIn("persist-credentials: false", write)
        self.assertIn("permissions:\n  contents: read", (ROOT / ".github/workflows/ci.yml").read_text())

    def test_local_aliases(self):
        for version in ("latest", "stable"):
            result = subprocess.run([SCRIPTS / "build-core-image.sh"], capture_output=True,
                                    env=dict(os.environ, VERSION=version, DRY_RUN="1"))
            self.assertNotEqual(result.returncode, 0)

    def test_manual_release_replay(self):
        data = b"approved fixture"
        asset = dict(name="SHA256SUMS", state="uploaded",
                     digest="sha256:" + hashlib.sha256(data).hexdigest())
        release = dict(tag_name=ALPHA, prerelease=True, draft=False, assets=[asset])
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / asset["name"]
            path.write_bytes(data)

            def replay(**changes):
                return subprocess.run(
                    [sys.executable, SCRIPTS / "check-prerelease-replay.py", ALPHA, tmp],
                    input=json.dumps(dict(release, **changes)), capture_output=True, text=True)

            for _ in range(2):
                self.assertEqual(replay().returncode, 0)
            for change in (dict(prerelease=False), dict(draft=True), dict(tag_name="v1.0.0"),
                           dict(assets=[]), dict(assets=[asset, asset]),
                           dict(assets=[dict(asset, digest=None)]),
                           dict(assets=[dict(asset, state="new")])):
                self.assertNotEqual(replay(**change).returncode, 0)
            path.write_bytes(b"changed")
            self.assertNotEqual(replay().returncode, 0)


SPEC = importlib.util.spec_from_file_location("publisher", SCRIPTS / "publish-core.py")
publisher = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(publisher)


class PublishTests(unittest.TestCase):
    def simulate(self, fault="", **overrides):
        version = overrides.get("GITHUB_REF_NAME", "v1.2.3")
        sha = "a" * 40
        manifest = b'{"schemaVersion":2}'
        digest = "sha256:" + hashlib.sha256(manifest).hexdigest()
        env = dict(GITHUB_REF_NAME=version, GITHUB_REF="refs/tags/" + version,
                   GITHUB_SHA=sha, GITHUB_REPOSITORY="example/core-test",
                   GITHUB_ACTOR="owner", GITHUB_ACTOR_ID="42", GITHUB_EVENT_NAME="push",
                   GITHUB_TRIGGERING_ACTOR="owner", GITHUB_RUN_ATTEMPT="1",
                   GITHUB_REF_PROTECTED="true", RELEASE_OWNER_ID="42", GH_TOKEN="fixture",
                   TAG_CREATED="true", TAG_FORCED="false", TAG_DELETED="false")
        env.update(overrides)
        self.pushes, self.releases = [], []

        def registry(path, auth):
            if path.startswith("/token?"):
                return (403, b"") if fault == "denied" else (200, b'{"token":"fixture"}')
            if "/tags/list" in path:
                return (404, b"") if fault == "hidden" else (
                    200, b'{"name":"example/core-test/core","tags":["older"]}')
            if fault == "ambiguous":
                return 404, b'{"errors":[{"code":"NAME_UNKNOWN"}]}'
            if self.pushes or fault == "existing image":
                return 200, b"changed" if fault == "replaced" else manifest
            return 404, b'{"errors":[{"code":"MANIFEST_UNKNOWN"}]}'

        def command(*args, stdin=None):
            if args[0] == "./scripts/release-channel.sh":
                return subprocess.check_output([SCRIPTS / "release-channel.sh"], text=True).strip()
            if args[0] == "git":
                return "d" * 40 if fault == "checkout" else sha
            if args[:2] == ("gh", "api"):
                if "releases?" in args[2]:
                    if fault == "api failure":
                        raise RuntimeError("offline")
                    if fault == "existing release" or (fault == "late release" and self.pushes):
                        return json.dumps([[], [{"tag_name": version, "draft": True}]])
                    return "[[]]"
                if fault == "deleted":
                    raise RuntimeError("missing ref")
                if "/git/ref/" in args[2]:
                    return json.dumps(dict(ref="refs/tags/" + version,
                                           object=dict(type="tag", sha="b" * 40)))
                moved = fault == "moved" or (fault == "late move" and self.pushes)
                return json.dumps(dict(sha="b" * 40, object=dict(
                    type="commit", sha="c" * 40 if moved else sha)))
            if args[0] == "docker" and "push" in args:
                self.pushes.append(args[-1])
                return version + ": digest: " + digest + " size: 123"
            if args[:3] == ("gh", "release", "create"):
                self.releases.append(args)
            elif args[0] not in ("docker", "./scripts/render-release-notes.sh"):
                self.fail(args)
            return ""

        with tempfile.TemporaryDirectory() as tmp, chdir(tmp), patch.dict(os.environ, env, clear=True), \
                patch.object(publisher, "run", command), patch.object(publisher, "registry_get", registry):
            Path("dist").mkdir()
            publisher.publish()

    def test_no_push(self):
        cases = [dict(fault=f) for f in ("existing image", "existing release", "denied",
                 "hidden", "ambiguous", "api failure", "moved", "deleted", "checkout")]
        cases += [dict(GITHUB_RUN_ATTEMPT="2"), dict(RELEASE_OWNER_ID=""),
                  dict(GH_TOKEN=""), dict(GITHUB_ACTOR_ID="7"), dict(GITHUB_TRIGGERING_ACTOR="other"),
                  dict(GITHUB_REF_PROTECTED="false"), dict(TAG_DELETED="true"),
                  dict(TAG_FORCED="true"), dict(TAG_CREATED="false"), dict(GITHUB_REF_NAME=ALPHA),
                  dict(GITHUB_REF_NAME="v1.2.3-rc.1"), dict(GITHUB_REF_NAME="v1.2.3-beta.2")]
        for case in cases:
            with self.subTest(case=case):
                with self.assertRaises(RuntimeError):
                    self.simulate(**case)
                self.assertEqual((self.pushes, self.releases), ([], []))

    def test_late_conflict_stops_release(self):
        for fault in ("late move", "late release", "replaced"):
            with self.assertRaises(RuntimeError):
                self.simulate(fault)
            self.assertEqual(len(self.pushes), 1)
            self.assertEqual(self.releases, [])

    def test_owner_final(self):
        self.simulate()
        self.assertEqual(self.pushes, ["ghcr.io/example/core-test/core:v1.2.3"])
        release, = self.releases
        self.assertEqual(release[3:6], ("v1.2.3", "--verify-tag", "--latest=false"))


if __name__ == "__main__":
    unittest.main()
