#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Extract the pinned RU baseline into a *new* directory from offline archives."""
import argparse
import hashlib
import shutil
import zipfile
from pathlib import Path, PurePosixPath

FILES = {
    "ru_en-1_9.argosmodel": "e9ba8bf722d10a4a4c39f74289d5938fd47eac08dbe4ed0afd22d89445a5c3ac",
    "en_zh-1_9.argosmodel": "433e7c4f034d87fbe2353161e05f18646d7999452f801a4e1f0378522b9850ab",
    "en_ar-1_0.argosmodel": "e2a6e84337f7ebbb55f9dc61dcba3a861c0d786ae5a46fa198fd8d6473f5c775",
    "vosk-model-small-ru-0.22.zip": "961d5ff98a17f4aa6de69864d0aa71fa5bac682301d2b5d17a3f24c5c99a46d4",
}

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archives", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    for name, digest in FILES.items():
        with (args.archives / name).open("rb") as f:
            h = hashlib.sha256()
            for chunk in iter(lambda: f.read(1048576), b""):
                h.update(chunk)
            if h.hexdigest() != digest:
                raise ValueError(f"Unexpected checksum for {name}")
    args.output.mkdir(mode=0o700)
    for name in FILES:
        with zipfile.ZipFile(args.archives / name) as archive:
            for entry in archive.infolist():
                path = PurePosixPath(entry.filename)
                if entry.is_dir() or path.is_absolute() or ".." in path.parts:
                    continue
                if name.endswith(".argosmodel"):
                    rel = PurePosixPath(*path.parts[1:])
                    if not (str(rel).startswith("model/") or str(rel) in
                            ("metadata.json", "README.md", "sentencepiece.model")):
                        continue
                    path = PurePosixPath(name.split("-")[0]) / rel
                target = args.output / path
                target.parent.mkdir(parents=True, exist_ok=True)
                with archive.open(entry) as src, target.open("xb") as dst:
                    shutil.copyfileobj(src, dst)

if __name__ == "__main__":
    main()
