#!/usr/bin/env python3
"""Install the pinned official Web App only (no Mattermost server/plugins)."""
import argparse
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

VERSION = "10.11.0"
SHA256 = "a61301ba01efe2b6173c2b7726ebf8e36fc0a804d5b5a5c5f8d2e75f74b43278"
URL = f"https://releases.mattermost.com/{VERSION}/mattermost-team-{VERSION}-linux-amd64.tar.gz"
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--dir", default="data/mattermost/client")
parser.add_argument("--archive", type=Path, help="Use a previously downloaded official archive")
args = parser.parse_args()
target = Path(args.dir).resolve()
target.parent.mkdir(parents=True, exist_ok=True)
with tempfile.TemporaryDirectory(dir=target.parent) as temp:
    temp = Path(temp)
    archive = args.archive or temp / "release.tar.gz"
    if not args.archive:
        curl = "/usr/bin/curl" if Path("/usr/bin/curl").exists() else "curl"
        subprocess.run([curl, "--fail", "--location", "--retry", "3", URL, "--output", str(archive)], check=True)
    digest = hashlib.sha256()
    with archive.open("rb") as src:
        for chunk in iter(lambda: src.read(1024 * 1024), b""):
            digest.update(chunk)
    if digest.hexdigest() != SHA256:
        raise SystemExit("SHA-256 mismatch; installation cancelled")
    stage = temp / "client"
    stage.mkdir()
    with tarfile.open(archive) as tar:
        for member in tar:
            prefix = "mattermost/client/"
            if not member.isfile():
                continue
            if member.name in ("mattermost/MIT-COMPILED-LICENSE.md", "mattermost/NOTICE.txt"):
                rel = Path(member.name).name
                rel = Path(rel)
            elif member.name.startswith(prefix):
                rel = Path(member.name[len(prefix):])
            else:
                continue
            if rel.is_absolute() or ".." in rel.parts:
                raise SystemExit("Unsafe archive path")
            dest = stage / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            with tar.extractfile(member) as src, dest.open("wb") as out:
                shutil.copyfileobj(src, out)
    if not (stage / "root.html").exists():
        raise SystemExit("Archive does not contain the expected web client")
    (stage / "TMS-UPSTREAM.txt").write_text(f"Mattermost Web App {VERSION}\n{URL}\nSHA256: {SHA256}\nUpstream source and licensing: https://github.com/mattermost/mattermost/tree/v{VERSION}\n")
    backup = target.with_name(target.name + ".previous")
    if backup.exists():
        raise SystemExit(f"Remove previous backup first: {backup}")
    if target.exists():
        os.rename(target, backup)
    try:
        os.rename(stage, target)
    except BaseException:
        if backup.exists():
            os.rename(backup, target)
        raise
    if backup.exists():
        shutil.rmtree(backup)
print(f"Installed Mattermost Web App {VERSION} in {target}")
