#!/usr/bin/env python3
"""Write the Silo plugin repository index for one Siloscope release.

Silo reads it from Admin → Plugins → Catalog → Add repository, then downloads
the binary for its own platform from the release and checks its SHA-256.

usage: plugin_index.py OWNER/REPO TAG MANIFEST DIST_DIR OUTPUT
"""
import hashlib
import json
import sys
from pathlib import Path

PLATFORMS = [("linux", "amd64"), ("linux", "arm64")]


def main(repository, tag, manifest_path, dist_dir, output):
    manifest = json.loads(Path(manifest_path).read_text())
    manifest.pop("checksum", None)  # each binary carries its own below
    manifest["version"] = tag.removeprefix("v")
    manifest["supported_platforms"] = [{"os": os_name, "arch": arch} for os_name, arch in PLATFORMS]
    base = f"https://github.com/{repository}/releases/download/{tag}/"
    binaries = {}
    for os_name, arch in PLATFORMS:
        name = f"siloscope-silo-plugin-{os_name}-{arch}"
        digest = hashlib.sha256((Path(dist_dir) / name).read_bytes()).hexdigest()
        binaries[f"{os_name}/{arch}"] = {"url": base + name, "checksum": digest}
    index = {"plugins": [{
        "manifest": manifest,
        "repo_url": f"https://github.com/{repository}",
        "checksums_url": base + "SHA256SUMS",
        "binaries": binaries,
    }]}
    Path(output).write_text(json.dumps(index, indent=2, ensure_ascii=False) + "\n")


if __name__ == "__main__":
    if len(sys.argv) != 6:
        sys.exit(__doc__)
    main(*sys.argv[1:])
