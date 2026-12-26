"""Single-attempt final release. Stop on any uncertain or conflicting state."""
import base64
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


OFFLINE = "v1.0.0"
MATERIALS = ("LICENSE", "THIRD-PARTY-NOTICES.txt", "dashboard.cdx.json",
             "inferbraid-v1.0.0-third-party-source.tar.gz")


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(*args, stdin=None):
    return subprocess.check_output(args, input=stdin, text=True).strip()


def github(path, *options):
    return json.loads(run("gh", "api", "repos/{owner}/{repo}/" + path, *options))


def check_github(version, expected):
    # A successful paginated listing includes drafts for the write-capable token.
    pages = github("releases?per_page=100", "--paginate", "--slurp")
    require(isinstance(pages, list) and pages, "Missing release listing")
    for page in pages:
        require(isinstance(page, list), "Invalid release listing")
        for release in page:
            tag = release["tag_name"]
            require(isinstance(tag, str) and tag and tag != version, "Release conflict")

    ref = github("git/ref/tags/" + version)
    require(ref["ref"] == "refs/tags/" + version, "Unexpected ref")
    obj = ref["object"]
    for _ in range(8):
        require(re.fullmatch("[0-9a-f]{40}", obj["sha"]), "Invalid object ID")
        if obj["type"] == "commit":
            require(obj["sha"] == expected, "Tag moved")
            return
        require(obj["type"] == "tag", "Unexpected tag target")
        tag = github("git/tags/" + obj["sha"])
        require(tag["sha"] == obj["sha"], "Unexpected tag object")
        obj = tag["object"]
    raise RuntimeError("Too many nested tags")


def registry_get(path, authorization):
    # Fixed host, no redirects. Never print tokens or raw response bodies.
    conn = http.client.HTTPSConnection("ghcr.io", timeout=30)
    try:
        conn.request("GET", path, headers={
            "Authorization": authorization,
            "Accept": "application/vnd.oci.image.manifest.v1+json, "
                      "application/vnd.docker.distribution.manifest.v2+json, "
                      "application/vnd.oci.image.index.v1+json, "
                      "application/vnd.docker.distribution.manifest.list.v2+json, application/json",
        })
        response = conn.getresponse()
        return response.status, response.read()
    finally:
        conn.close()


def check_image(name, version, expected=None):
    credentials = os.environ["GITHUB_ACTOR"] + ":" + os.environ["GH_TOKEN"]
    status, body = registry_get("/token?service=ghcr.io&scope=repository:" + name + ":pull",
                                "Basic " + base64.b64encode(credentials.encode()).decode())
    require(status == 200, "Registry token unavailable")
    token = json.loads(body)["token"]
    require(isinstance(token, str) and token, "Invalid registry token")
    auth = "Bearer " + token
    prefix = "/v2/" + name
    status, body = registry_get(prefix + "/tags/list?n=1", auth)
    require(status == 200, "Cannot establish registry visibility")
    listing = json.loads(body)
    require(listing["name"] == name and isinstance(listing["tags"], list),
            "Unknown registry namespace")
    status, body = registry_get(prefix + "/manifests/" + version, auth)
    if expected is None:
        require(version not in listing["tags"] and status == 404 and
                [e["code"] for e in json.loads(body)["errors"]] == ["MANIFEST_UNKNOWN"],
                "Image already exists or absence is uncertain")
    else:
        require(status == 200 and "sha256:" + hashlib.sha256(body).hexdigest() == expected,
                "Pushed manifest unavailable or changed")


def file_hash(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def image_id(image, docker=("docker",)):
    info, = json.loads(run(*docker, "image", "inspect", image))
    require(info["Os"] == "linux" and info["Architecture"] == "amd64"
            and re.fullmatch("sha256:[0-9a-f]{64}", info["Id"]), "Invalid image identity")
    return info["Id"]


def compare_program(identity, binary):
    # Copy from a stopped container. Never execute downloaded code in the write job.
    container = run("docker", "create", "--pull=never", "--network=none",
                    "--platform=linux/amd64", identity)
    try:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "core"
            run("docker", "cp", container + ":/usr/local/bin/inferbraid", str(target))
            require(not target.is_symlink() and target.is_file()
                    and file_hash(target) == file_hash(binary), "Image program mismatch")
    finally:
        run("docker", "rm", "-v", container)


def package_manifest(image, identity, *, preparing):
    env = os.environ
    version = env["GITHUB_REF_NAME"]
    require(re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", version)
            and re.fullmatch("[0-9a-f]{40}", env["GITHUB_SHA"])
            and env["GITHUB_RUN_ID"].isdigit() and env["GITHUB_RUN_ATTEMPT"].isdigit(),
            "Invalid package context")
    dist = Path("dist")
    binary = dist / f"inferbraid-{version}-linux-amd64"
    info = dist / (binary.name + ".buildinfo")
    checksum = dist / (binary.name + ".sha256")
    files = [binary, info, checksum, dist / "core.tar"]
    if version == OFFLINE:
        files.extend(dist / name for name in MATERIALS)
    expected = set(files)
    if not preparing:
        expected.add(dist / "package.json")
    require(not dist.is_symlink() and set(dist.iterdir()) == expected
            and all(not p.is_symlink() and p.is_file() and p.stat().st_size for p in expected),
            "Invalid package contents")
    hashes = {p.name: file_hash(p) for p in files}
    require(checksum.read_bytes() == f"{hashes[binary.name]}  {binary.name}\n".encode(),
            "Binary checksum mismatch")
    require(re.fullmatch(
        f"version={re.escape(version)}\ngo=go1\\.26\\.12\nplatform=linux/amd64\n"
        f"commit={env['GITHUB_SHA']}\n" + r"node=v22\.\d+\.\d+\nnpm=\d+\.\d+\.\d+\n",
        info.read_bytes().decode("ascii")), "Unexpected build metadata")
    return json.dumps(dict(commit=env["GITHUB_SHA"], version=version, image=image,
                           image_id=identity, platform="linux/amd64", files=hashes,
                           run=env["GITHUB_RUN_ID"], attempt=env["GITHUB_RUN_ATTEMPT"]),
                      sort_keys=True).encode()


def prepare():
    env = os.environ
    require(run("git", "rev-parse", "HEAD") == env["GITHUB_SHA"], "Build checkout mismatch")
    image = env["IMAGE"] + ":" + env["GITHUB_REF_NAME"]
    identity = image_id(image)
    manifest = package_manifest(image, identity, preparing=True)
    compare_program(identity, Path(f"dist/inferbraid-{env['GITHUB_REF_NAME']}-linux-amd64"))
    Path("dist/package.json").write_bytes(manifest)
    print("manifest=" + hashlib.sha256(manifest).hexdigest())


def verify_package(image, binary):
    path = Path("dist/package.json")
    require(not path.is_symlink() and path.is_file(), "Missing package manifest")
    manifest = path.read_bytes()
    require(hashlib.sha256(manifest).hexdigest() == os.environ.get("PACKAGE_SHA256"),
            "Untrusted package manifest")
    identity = json.loads(manifest)["image_id"]
    require(manifest == package_manifest(image, identity, preparing=False),
            "Package differs from verified build")
    run("docker", "load", "-i", "dist/core.tar")
    require(image_id(image) == identity, "Loaded image mismatch")
    compare_program(identity, Path(binary))
    return identity


def asset_manifest(paths):
    return "".join(f"{file_hash(Path(p))}  {Path(p).name}\n" for p in paths).encode()


def verify_downloads():
    env = os.environ
    require(env["GITHUB_REF_NAME"] == OFFLINE and not env.get("GH_TOKEN"), "Invalid download job")
    base = f"https://github.com/{env['GITHUB_REPOSITORY']}/releases/download/{OFFLINE}/"
    binary = "inferbraid-v1.0.0-linux-amd64"
    digest = "core-image-v1.0.0.digest"
    files = [binary, binary + ".sha256", binary + ".buildinfo", digest, digest + ".sha256",
             "core.tar", *MATERIALS]
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        paths = [root / name for name in files]
        sums = root / "SHA256SUMS"
        for path in [sums, *paths]:
            run("curl", "-q", "--fail", "--silent", "--show-error", "--location",
                "--proto", "=https", "--output", str(path), base + path.name)
        require(file_hash(sums) == env["CHECKSUMS"] and sums.read_bytes() == asset_manifest(paths),
                "Public assets differ from published files")
        run("docker", "load", "-i", str(root / "core.tar"))
        identity = image_id("ghcr.io/" + env["GITHUB_REPOSITORY"].lower() + "/core:" + OFFLINE)
        require(identity == env["IDENTITY"], "Public archive image mismatch")
        compare_program(identity, root / binary)
        subprocess.run(["./scripts/verify-public-release.sh"], check=True,
                       env=dict(env, VERSION=OFFLINE, INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR=tmp))


def publish():
    env = os.environ
    version = env["GITHUB_REF_NAME"]
    sha = env["GITHUB_SHA"]
    owner = env["RELEASE_OWNER_ID"]
    require(env["GITHUB_RUN_ATTEMPT"] == "1" and env["GITHUB_EVENT_NAME"] == "push"
            and env["GITHUB_REF_PROTECTED"] == "true" and env["GH_TOKEN"]
            and re.fullmatch("[1-9][0-9]*", owner) and env["GITHUB_ACTOR_ID"] == owner
            and env["GITHUB_ACTOR"] == env["GITHUB_TRIGGERING_ACTOR"]
            and run("./scripts/release-channel.sh") == "publish=true", "Unauthorized event")
    require(run("git", "rev-parse", "HEAD") == sha, "Checkout mismatch")
    name = env["GITHUB_REPOSITORY"].lower() + "/core"
    image = "ghcr.io/" + name + ":" + version
    binary = "dist/inferbraid-" + version + "-linux-amd64"
    identity = verify_package(image, binary)
    with tempfile.TemporaryDirectory() as config:
        docker = ("docker", "--config", config)
        run(*docker, "login", "ghcr.io", "-u", env["GITHUB_ACTOR"], "--password-stdin",
            stdin=env["GH_TOKEN"])
        check_image(name, version)
        check_github(version, sha)
        require(image_id(image, docker) == identity, "Push target changed")
        output = run(*docker, "push", image)
        digest, = re.findall(r"\bdigest: (sha256:[0-9a-f]{64})\b", output)
        if version == OFFLINE:
            ref = "ghcr.io/" + name + "@" + digest
            run(*docker, "pull", "--platform=linux/amd64", ref)
            require(image_id(ref, docker) == identity, "Registry image differs from package")
            compare_program(identity, Path(binary))
    asset = Path("dist/core-image-" + version + ".digest")
    asset.write_text(digest + "\n")
    checksum = str(asset) + ".sha256"
    Path(checksum).write_text(hashlib.sha256(asset.read_bytes()).hexdigest() + "  " + asset.name + "\n")
    notes = "dist/RELEASE_NOTES.md"
    run("./scripts/render-release-notes.sh", version, digest, notes)
    assets = [binary, binary + ".sha256", binary + ".buildinfo", str(asset), checksum]
    if version == OFFLINE:
        assets.extend(["dist/core.tar", *("dist/" + name for name in MATERIALS)])
        sums = Path("dist/SHA256SUMS")
        sums.write_bytes(asset_manifest(assets))
        assets.append(str(sums))
        manifest_hash = file_hash(sums)
        with Path(notes).open("a") as description:
            print("\nSHA256SUMS · SHA-256 `" + manifest_hash + "`", file=description)
        with open(env["GITHUB_OUTPUT"], "a") as out:
            print("checksums=" + manifest_hash, file=out)
            print("identity=" + identity, file=out)
    check_image(name, version, digest)
    check_github(version, sha)
    run("gh", "release", "create", version, "--verify-tag", "--latest=false",
        "--title", "InferBraid Core " + version, "--notes-file", notes,
        *assets)


if __name__ == "__main__":
    if sys.argv[1:] == ["--prepare"]:
        prepare()
    elif sys.argv[1:] == ["--verify-downloads"]:
        verify_downloads()
    else:
        require(len(sys.argv) == 1, "Invalid arguments")
        publish()
