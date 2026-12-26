"""Single-attempt final release. Stop on any uncertain or conflicting state."""
import base64
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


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
    run("docker", "load", "-i", "dist/core.tar")
    with tempfile.TemporaryDirectory() as config:
        docker = ("docker", "--config", config)
        run(*docker, "login", "ghcr.io", "-u", env["GITHUB_ACTOR"], "--password-stdin",
            stdin=env["GH_TOKEN"])
        check_image(name, version)
        check_github(version, sha)
        output = run(*docker, "push", image)
    digest, = re.findall(r"\bdigest: (sha256:[0-9a-f]{64})\b", output)
    asset = Path("dist/core-image-" + version + ".digest")
    asset.write_text(digest + "\n")
    checksum = str(asset) + ".sha256"
    Path(checksum).write_text(hashlib.sha256(asset.read_bytes()).hexdigest() + "  " + asset.name + "\n")
    notes = "dist/RELEASE_NOTES.md"
    run("./scripts/render-release-notes.sh", version, digest, notes)
    check_image(name, version, digest)
    check_github(version, sha)
    run("gh", "release", "create", version, "--verify-tag", "--latest=false",
        "--title", "InferBraid Core " + version, "--notes-file", notes,
        binary, binary + ".sha256", binary + ".buildinfo", str(asset), checksum)


if __name__ == "__main__":
    publish()
