"""Build a self-contained Ubuntu amd64 release from the normal service definitions."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
DIST = ROOT / "dist"
VERSION = "2026.12.01-go-vue-mongo-amd64"
RELEASE = "lan-chat-ubuntu-amd64-20261201-go-vue-mongo"
IMAGES = {key: f"comm-tcp-{key}:{VERSION}" for key in ("chat", "frontend", "mongo")}
PLATFORM = "linux/amd64"
SOURCE_PATHS = (
    "cmd", "internal", "frontend", "scripts", "deploy", "tests", "go.mod",
    "go.sum", "README.md", "Dockerfile", "compose.yaml", "compose.desktop.yaml", ".dockerignore", ".gitignore", ".env.example",
    "package.json", "package-lock.json", "playwright.config.js",
)
SOURCE_EXCLUDES = {"node_modules", "__pycache__", "dist", ".git", "data", "certs", ".DS_Store"}


def run(*args, **kwargs):
    return subprocess.run(args, check=True, cwd=ROOT, **kwargs)


def output(*args):
    return run(*args, stdout=subprocess.PIPE, text=True).stdout.strip()


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def clean_metadata(info):
    info.uid = info.gid = 0
    info.uname = info.gname = "root"
    info.pax_headers = {}
    return info


def source_filter(info):
    parts = Path(info.name).parts
    if (SOURCE_EXCLUDES.intersection(parts) or info.issym() or info.islnk()
            or any(part.startswith(".env") and part != ".env.example" for part in parts)
            or info.name.endswith((".key", ".pem", ".db", ".pyc"))):
        return None
    return clean_metadata(info)


def create_source_archive():
    archive = DIST / "lan-chat-source.tar.gz"
    temporary = archive.with_suffix(".tmp")
    with tarfile.open(temporary, "w:gz") as tar:
        for name in SOURCE_PATHS:
            tar.add(ROOT / name, arcname=f"lan-chat/{name}", filter=source_filter)
    temporary.replace(archive)
    return archive


def release_compose():
    # Compose parses its own schema. Preserve variable expressions so no build
    # host credentials, volumes, paths or optional values travel in the package.
    raw = output("docker", "compose", "--env-file", os.devnull, "-f", "compose.yaml",
                 "config", "--no-interpolate", "--no-path-resolution", "--no-normalize",
                 "--format", "json")
    config = json.loads(raw)
    if set(config["services"]) != set(IMAGES):
        raise ValueError("Update the offline image list to match compose.yaml")
    for name, service in config["services"].items():
        service.pop("build", None)
        service.update(image=IMAGES[name], platform=PLATFORM, pull_policy="never")
    return config


def stage_release(stage):
    release_dir = ROOT / "deploy/ubuntu-amd64"
    shutil.copy2(ROOT / "README.md", stage / "README.md")
    for name in ("install.sh", "upgrade.sh", "verify-release.sh"):
        shutil.copy2(release_dir / name, stage / name)
    for name in ("部署说明.md", "升级说明.md", "验证记录.md"):
        if (release_dir / name).is_file():
            shutil.copy2(release_dir / name, stage / name)
    for rel in ("scripts/host-ips.sh", "scripts/generate-certs.sh", "deploy/mongo-init.js", ".env.example"):
        dest = stage / rel
        dest.parent.mkdir(exist_ok=True)
        shutil.copy2(ROOT / rel, dest)
    # The JSON form is valid YAML and can be read directly by Docker Compose.
    (stage / "compose.yaml").write_text(json.dumps(release_compose(), indent=2) + "\n")
    for name, context in (("chat", "."), ("frontend", "frontend")):
        run("docker", "buildx", "build", "--load", "--platform", PLATFORM, "-t", IMAGES[name], context)
    manifests = json.loads(output("docker", "buildx", "imagetools", "inspect", "mongo:latest", "--raw"))
    digest = next(m["digest"] for m in manifests["manifests"]
                  if m["platform"]["os"] == "linux" and m["platform"]["architecture"] == "amd64")
    mongo = "mongo@" + digest
    run("docker", "pull", "--platform", PLATFORM, mongo)
    run("docker", "tag", mongo, IMAGES["mongo"])
    (stage / "mongo-image.txt").write_text(mongo + "\n")
    for image in IMAGES.values():
        architecture = output("docker", "image", "inspect", image, "--format", "{{.Os}}/{{.Architecture}}")
        if architecture != PLATFORM:
            raise ValueError(f"Unexpected architecture for {image}: {architecture}")
    # Keep the standalone backend executable included by previous offline releases.
    container = output("docker", "create", "--platform", PLATFORM, IMAGES["chat"])
    try:
        run("docker", "cp", f"{container}:/lanchat", str(stage / "lanchat"))
    finally:
        run("docker", "rm", container, stdout=subprocess.DEVNULL)
    run("docker", "image", "save", "--platform", PLATFORM, "-o", str(stage / "images.tar"), *IMAGES.values())
    manifest = "".join(f"{sha256(p)}  {p.relative_to(stage)}\n" for p in sorted(stage.rglob("*")) if p.is_file())
    (stage / "SHA256SUMS").write_text(manifest)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source-only", action="store_true", help="Build the source archive only")
    args = parser.parse_args()
    DIST.mkdir(exist_ok=True)
    print(create_source_archive(), flush=True)
    if args.source_only:
        return
    with tempfile.TemporaryDirectory(dir=DIST) as tmp:
        stage = Path(tmp) / "lan-chat-ubuntu-amd64"
        stage.mkdir()
        stage_release(stage)
        archive = DIST / f"{RELEASE}.tar.gz"
        temporary = Path(tmp) / archive.name
        with tarfile.open(temporary, "w:gz", compresslevel=1) as tar:
            tar.add(stage, arcname=stage.name, filter=clean_metadata)
        with tarfile.open(temporary, "r|gz") as tar:
            expected = dict(line.split("  ", 1)[::-1] for line in (stage / "SHA256SUMS").read_text().splitlines())
            for member in tar:
                rel = str(Path(member.name).relative_to(stage.name))
                if member.isfile() and rel != "SHA256SUMS":
                    with tar.extractfile(member) as stream:
                        if hashlib.file_digest(stream, "sha256").hexdigest() != expected.pop(rel):
                            raise ValueError(f"Archive checksum mismatch for {rel}")
            if expected:
                raise ValueError(f"Archive missing {list(expected)}")
        temporary.replace(archive)
        checksum = sha256(archive)
        archive.with_suffix(".gz.sha256").write_text(f"{checksum}  {archive.name}\n")
        print(f"{archive}  SHA256 {checksum}")


if __name__ == "__main__":
    main()
