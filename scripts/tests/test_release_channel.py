"""Offline push and replay tests. No GitHub credentials or Docker required."""
import hashlib
import io
import importlib.util
from contextlib import chdir, redirect_stdout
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
        self.assertIn("python3 scripts/publish-core.py --prepare", read)
        self.assertIn("manifest: ${{ steps.seal.outputs.manifest }}", read)
        self.assertIn("artifact-ids: ${{ needs.package.outputs.artifact }}", write)
        self.assertIn("PACKAGE_SHA256: ${{ needs.package.outputs.manifest }}", write)
        self.assertIn("python3 scripts/publish-core.py", write)
        self.assertNotRegex(write, r"npm ci|docker build|push: true|make artifacts")
        self.assertIn("persist-credentials: false", write)
        self.assertIn("permissions:\n  contents: read", (ROOT / ".github/workflows/ci.yml").read_text())

    def test_offline_materials_and_notes(self):
        spec = importlib.util.spec_from_file_location("materials", SCRIPTS / "v1-materials.py")
        materials = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(materials)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "notes"
            for version in ("v1.0.0", "v1.0.1"):
                digest = "sha256:" + "1" * 64
                subprocess.check_output([SCRIPTS / "render-release-notes.sh", version, digest, path])
                self.assertIn(digest, path.read_text())
                self.assertEqual("docker load -i core.tar" in path.read_text(), version == "v1.0.0")
                self.assertEqual("免签" in path.read_text(), version == "v1.0.0")
            with patch.dict(os.environ, GITHUB_REF_NAME="v1.0.0"), self.assertRaisesRegex(
                    ValueError, "Unexpected source"):
                materials.build(path)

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
        build_version = version if version == publisher.OFFLINE else "v1.2.3"
        sha = "a" * 40
        manifest = b'{"schemaVersion":2}'
        digest = "sha256:" + hashlib.sha256(manifest).hexdigest()
        env = dict(GITHUB_REF_NAME=version, GITHUB_REF="refs/tags/" + version,
                   GITHUB_SHA=sha, GITHUB_RUN_ID="1234", IMAGE="ghcr.io/example/core-test/core",
                   GITHUB_REPOSITORY="example/core-test",
                   GITHUB_ACTOR="owner", GITHUB_ACTOR_ID="42", GITHUB_EVENT_NAME="push",
                   GITHUB_TRIGGERING_ACTOR="owner", GITHUB_RUN_ATTEMPT="1",
                   GITHUB_REF_PROTECTED="true", RELEASE_OWNER_ID="42", GH_TOKEN="fixture",
                   TAG_CREATED="true", TAG_FORCED="false", TAG_DELETED="false")
        env.update(overrides)
        self.pushes, self.releases = [], []
        self.loads, self.logins = 0, 0
        building = True
        identity = "sha256:" + "e" * 64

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
                return "d" * 40 if fault == "checkout" and not building else sha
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
            if args[0] == "docker" and args[-3:-1] == ("image", "inspect"):
                if self.logins:
                    self.assertEqual(args[1], "--config")
                expected = env["IMAGE"] + ":" + build_version
                if self.pushes:
                    expected = env["IMAGE"] + "@" + digest
                self.assertEqual(args[-1], expected)
                mismatch = not building and (fault == "wrong image" or
                                             (fault == "registry identity" and self.pushes) or
                                             (fault == "retagged" and self.logins))
                arch = "arm64" if not building and fault == "wrong arch" else "amd64"
                return json.dumps([dict(Os="linux", Architecture=arch,
                                        Id="sha256:" + "f" * 64 if mismatch else identity)])
            if args[:2] == ("docker", "load"):
                self.loads += 1
            if args[:2] == ("docker", "create"):
                self.assertEqual(args[-1], identity)
                self.assertIn("--pull=never", args)
                return "stopped"
            if args[:2] == ("docker", "cp"):
                Path(args[-1]).write_bytes(b"other" if not building and fault == "wrong program"
                                           else b"program")
            if args[0] == "docker" and "login" in args:
                self.logins += 1
            if args[0] == "docker" and "pull" in args:
                self.assertEqual(args[1], "--config")
                self.assertEqual(args[-1], env["IMAGE"] + "@" + digest)
                self.assertEqual(self.logins, 1)
                if fault == "pull":
                    raise RuntimeError("Pull failed")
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
            dist = Path("dist")
            dist.mkdir()
            binary = dist / f"inferbraid-{build_version}-linux-amd64"
            if build_version == publisher.OFFLINE:
                os.environ["GITHUB_OUTPUT"] = str(Path(tmp) / "outputs")
                for name in publisher.MATERIALS:
                    (dist / name).write_bytes(b"material")
            info = dist / (binary.name + ".buildinfo")
            checksum = dist / (binary.name + ".sha256")
            archive = dist / "core.tar"
            seal = dist / "package.json"
            binary.write_bytes(b"program")
            archive.write_bytes(b"archive")
            info.write_text(f"version={build_version}\ngo=go1.26.12\nplatform=linux/amd64\ncommit={sha}\n"
                            "node=v22.22.0\nnpm=10.9.4\n")
            if fault == "old toolchain":
                info.write_text(info.read_text().replace("go1.26.12", "go1.26.0"))
            checksum.write_text(publisher.file_hash(binary) + "  " + binary.name + "\n")
            out = io.StringIO()
            with patch.dict(os.environ, GITHUB_REF_NAME=build_version, GITHUB_RUN_ATTEMPT="1"), \
                    redirect_stdout(out):
                publisher.prepare()
            building = False
            os.environ["PACKAGE_SHA256"] = out.getvalue().strip().split("=")[1]
            if fault == "material":
                (dist / "LICENSE").write_bytes(b"altered")
            if fault == "missing":
                archive.unlink()
            elif fault == "extra":
                (dist / "unexpected").touch()
            elif fault == "symlink":
                archive.unlink()
                archive.symlink_to(binary.name)
            elif fault == "other run":
                os.environ["GITHUB_RUN_ID"] = "4321"
            elif fault == "no output":
                del os.environ["PACKAGE_SHA256"]
            elif fault == "archive":
                archive.write_bytes(b"other")
            elif fault == "binary":
                binary.write_bytes(b"other")
            elif fault == "checksum":
                checksum.write_text("0" * 64 + "  " + binary.name + "\n")
            elif fault == "recomputed manifest":
                binary.write_bytes(b"other")
                checksum.write_text(publisher.file_hash(binary) + "  " + binary.name + "\n")
                seal.write_bytes(publisher.package_manifest(env["IMAGE"] + ":" + version,
                                                            identity, preparing=False))
            elif fault in ("commit", "platform", "version"):
                info.write_text(info.read_text().replace(fault + "=", fault + "=wrong"))
            publisher.publish()

    def test_offline_release(self):
        self.simulate(GITHUB_REF_NAME=publisher.OFFLINE)
        release, = self.releases
        self.assertEqual(len(release[release.index("--notes-file") + 2:]), 11)
        self.assertIn("dist/core.tar", release)
        self.assertIn("dist/SHA256SUMS", release)
        for name in publisher.MATERIALS:
            self.assertIn("dist/" + name, release)
        for fault in ("material", "pull", "registry identity", "replaced", "late move", "denied"):
            with self.subTest(fault=fault), self.assertRaises(RuntimeError):
                self.simulate(fault, GITHUB_REF_NAME=publisher.OFFLINE)
            self.assertEqual(len(self.pushes), int(fault not in ("material", "denied")))
            self.assertFalse(self.releases)

    def test_downloads(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = dict(GITHUB_REF_NAME=publisher.OFFLINE, GH_TOKEN="", IDENTITY="known",
                       GITHUB_REPOSITORY="example/core-test")
            binary = "inferbraid-v1.0.0-linux-amd64"
            digest = "core-image-v1.0.0.digest"
            names = [binary, binary + ".sha256", binary + ".buildinfo", digest, digest + ".sha256",
                     "core.tar", *publisher.MATERIALS]
            for name in names:
                (root / name).write_bytes(b"fixture")
            sums = root / "SHA256SUMS"
            sums.write_bytes(publisher.asset_manifest([root / n for n in names]))
            env["CHECKSUMS"] = publisher.file_hash(sums)

            def download(*args):
                if args[0] == "curl":
                    self.assertEqual(args[1], "-q")
                    self.assertNotIn("-H", args)
                    target = Path(args[-2])
                    self.assertTrue(args[-1].endswith("/v1.0.0/" + target.name))
                    data = (root / target.name).read_bytes()
                    target.write_bytes(b"bad" if target.name == fault else data)
                else:
                    self.assertEqual(args[:2], ("docker", "load"))

            for fault in ["", "identity", "SHA256SUMS", *names]:
                identity = "wrong" if fault == "identity" else "known"
                with self.subTest(fault=fault), patch.dict(os.environ, env, clear=True), \
                        patch.object(publisher, "run", download), patch.object(publisher, "image_id", return_value=identity), \
                        patch.object(publisher, "compare_program") as compare, patch.object(subprocess, "run") as drill:
                    if fault:
                        with self.assertRaises(RuntimeError):
                            publisher.verify_downloads()
                        drill.assert_not_called()
                    else:
                        publisher.verify_downloads()
                        compare.assert_called_once()
                        drill.assert_called_once()

    def test_package_rejection(self):
        for fault in ("old toolchain", "missing", "extra", "symlink", "other run", "no output", "archive",
                      "binary", "checksum", "recomputed manifest", "commit", "platform", "version",
                      "wrong image", "wrong arch", "wrong program", "retagged"):
            with self.subTest(fault=fault):
                with self.assertRaises(RuntimeError):
                    self.simulate(fault)
                self.assertEqual((self.pushes, self.releases), ([], []))
                self.assertEqual(self.logins, int(fault == "retagged"))
                self.assertEqual(self.loads, int(fault in ("wrong image", "wrong arch",
                                                           "wrong program", "retagged")))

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
        self.assertNotIn("dist/core.tar", release)
        self.assertEqual(release[3:6], ("v1.2.3", "--verify-tag", "--latest=false"))


if __name__ == "__main__":
    unittest.main()
