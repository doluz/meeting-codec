"""Runs the meeting-codec binary for this platform.

On first use it downloads the release archive from GitHub, checks its SHA-256
against the release's checksums.txt, and keeps the binary in the user cache.
"""

from __future__ import annotations

import hashlib
import os
import platform
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
import zipfile
from pathlib import Path

__version__ = "0.1.0"
REPO = "doluz/meeting-codec"


def _target() -> tuple[str, str]:
    osname = {"Darwin": "darwin", "Linux": "linux", "Windows": "windows"}.get(platform.system())
    arch = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}.get(platform.machine().lower())
    if not osname or not arch:
        raise RuntimeError(f"no meeting-codec build for {platform.system()}/{platform.machine()}")
    return osname, arch


def _cache() -> Path:
    base = os.environ.get("XDG_CACHE_HOME") or (
        os.path.join(os.environ.get("LOCALAPPDATA", ""), "cache") if os.name == "nt" else os.path.expanduser("~/.cache")
    )
    return Path(base) / "meeting-codec" / __version__


def _get(url: str) -> bytes:
    with urllib.request.urlopen(url, timeout=60) as r:  # noqa: S310 (fixed https URL)
        return r.read()


def ensure() -> Path:
    osname, arch = _target()
    exe = "mcodec.exe" if osname == "windows" else "mcodec"
    binary = _cache() / exe
    if binary.exists():
        return binary
    ext = "zip" if osname == "windows" else "tar.gz"
    name = f"meeting-codec_{__version__}_{osname}_{arch}.{ext}"
    base = f"https://github.com/{REPO}/releases/download/v{__version__}"
    archive = _get(f"{base}/{name}")
    sums = {f[1]: f[0] for f in (l.split() for l in _get(f"{base}/checksums.txt").decode().splitlines()) if len(f) == 2}
    if sums.get(name) != hashlib.sha256(archive).hexdigest():
        raise RuntimeError(f"checksum mismatch for {name}")
    binary.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp) / name
        path.write_bytes(archive)
        if ext == "zip":
            with zipfile.ZipFile(path) as z:
                data = z.read(exe)
        else:
            with tarfile.open(path) as t:
                member = t.extractfile(exe)
                if member is None:
                    raise RuntimeError(f"{exe} is not in {name}")
                data = member.read()
        part = binary.with_suffix(".part")
        part.write_bytes(data)
        part.chmod(0o755)
        part.replace(binary)
    return binary


def main() -> None:
    try:
        binary = ensure()
    except Exception as err:  # noqa: BLE001
        print(f"meeting-codec: {err}", file=sys.stderr)
        print("Install another way: https://github.com/doluz/meeting-codec#install", file=sys.stderr)
        sys.exit(1)
    if os.name == "nt":
        sys.exit(subprocess.call([str(binary), *sys.argv[1:]]))
    os.execv(str(binary), [str(binary), *sys.argv[1:]])
