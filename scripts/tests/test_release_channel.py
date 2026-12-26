"""Offline push and replay tests. No GitHub credentials or Docker required."""
import hashlib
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
        self.assertIn("if: needs.pre-publish.outputs.publish == 'true' && !contains(github.ref_name, '-')", write)
        self.assertIn('gh release create "$VERSION" --verify-tag', write)
        self.assertNotRegex(write, r"release (edit|delete|upload)|--clobber|:(latest|stable)")
        self.assertIn("tags: |\n            ${{ env.IMAGE }}:${{ env.VERSION }}\n\n", write)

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


if __name__ == "__main__":
    unittest.main()
