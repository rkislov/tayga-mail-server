#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Install Gomon's pinned GigaAM source with the patched ONNX dependency."""
import argparse
import hashlib
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
from pathlib import Path

REVISION = "323ca6982c2238f9a7dd728e769dce09e1bcb908"
URL = f"https://github.com/salute-developers/GigaAM/archive/{REVISION}.tar.gz"
SHA256 = "e7296f7d83607fe4476d29911cd9d85b391d3b72e0920d0f3eae7e9c7db4d8c1"


def prepare_source(work):
    archive = work / "gigaam.tar.gz"
    with urllib.request.urlopen(URL, timeout=90) as src, archive.open("wb") as out:
        shutil.copyfileobj(src, out)
    with archive.open("rb") as src:
        if hashlib.file_digest(src, "sha256").hexdigest() != SHA256:
            raise ValueError("unexpected GigaAM SHA-256")
    with tarfile.open(archive, "r:gz") as src:
        src.extractall(work, filter="data")
    project = work / f"GigaAM-{REVISION}"
    # GigaAM's upstream pin excludes security updates. Change only this
    # requirement in the verified source before pip builds the wheel.
    metadata = project / "pyproject.toml"
    content = metadata.read_text(encoding="utf-8")
    old = '"onnx==1.19.*"'
    if content.count(old) != 1:
        raise ValueError("unexpected GigaAM ONNX requirement")
    metadata.write_text(content.replace(old, '"onnx==1.22.*"'), encoding="utf-8")
    return project


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--apple", action="store_true", help="include the MLX encoder on Apple Silicon")
    args = parser.parse_args()
    packages = "requirements-apple.txt" if args.apple else "requirements-gigaam.txt"
    requirements = Path(__file__).with_name(packages)
    pip = [sys.executable, "-m", "pip"]
    with tempfile.TemporaryDirectory() as work:
        source = prepare_source(Path(work))
        subprocess.run([*pip, "install", "-r", requirements, source], check=True)
    subprocess.run([*pip, "check"], check=True)


if __name__ == "__main__":
    main()
