#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Compare a Microsoft Exchange Protocols ZIP with the reviewed inventory."""
import argparse
import difflib
import hashlib
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parents[1]
INVENTORY = ROOT / "docs" / "flowsync-protocols.tsv"


def inspect(archive, rops):
    # Read each entry through ZipFile for CRC verification. No path supplied
    # by the archive is ever used to create files.
    records = {}
    with zipfile.ZipFile(archive) as source:
        for entry in source.infolist():
            if entry.is_dir() or not entry.filename.lower().endswith(".pdf"):
                continue
            match = re.fullmatch(r"\[(MS-[A-Z0-9]+)\]\.pdf", Path(entry.filename).name)
            if not match or match[1] in records:
                raise ValueError(f"unrecognized or duplicate PDF: {entry.filename}")
            key = match[1]
            data = source.read(entry)
            args = ["pdftotext", "-layout", "-enc", "UTF-8"]
            if key != "MS-OXCROPS":
                args.extend(["-l", "4"])
            pdf = subprocess.run(
                args + ["-", "-"], input=data, stdout=subprocess.PIPE, check=True
            ).stdout
            version = re.search(rb"\[" + key.encode() + rb"\]\s*-\s*v(\d{8})\b", pdf)
            if not version:
                raise ValueError(f"no revision for {key}")
            records[key] = (version[1].decode(), hashlib.sha256(data).hexdigest())
            if key == "MS-OXCROPS":
                rops.write_bytes(pdf)
    if not rops.is_file():
        raise ValueError("missing MS-OXCROPS")
    lines = ["document\trevision\tpdf_sha256\n"]
    for key, (revision, digest) in sorted(records.items()):
        lines.append(f"{key}\t{revision}\t{digest}\n")
    return lines


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path)
    parser.add_argument("--print-inventory", action="store_true",
                        help="print a candidate TSV instead of checking the repository")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        rops = Path(tmp) / "MS-OXCROPS.txt"
        actual = inspect(args.archive, rops)
        if args.print_inventory:
            sys.stdout.writelines(actual)
            return 0
        expected = INVENTORY.read_text(encoding="utf-8").splitlines(keepends=True)
        sys.stdout.writelines(difflib.unified_diff(
            expected, actual, fromfile=INVENTORY.name, tofile=args.archive.name
        ))
        print(f"Checked {len(actual) - 1} protocol PDFs", flush=True)
        result = subprocess.run(
            ["go", "test", "-count=1", "-run", "^TestMAPIROPCatalog$", "./internal/flowsync"],
            cwd=ROOT, env=dict(os.environ, TAYGA_MS_OXCROPS_TXT=str(rops)),
        )
        return result.returncode or int(actual != expected)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, zipfile.BadZipFile, subprocess.CalledProcessError) as err:
        sys.exit(str(err))
