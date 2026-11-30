#!/usr/bin/env python3
"""Build Fenghuang installers and compress Debian payloads for distribution."""

import argparse
import gzip
import lzma
import os
from pathlib import Path
import subprocess
import sys
import tempfile


PLATFORMS = "darwin/universal,darwin/arm64,darwin/amd64,linux/amd64,linux/arm64"
DEB_MEMBERS = ("debian-binary", "control.tar.gz", "data.tar.gz")


def ar_output(package, operation, *members):
    return subprocess.check_output(["ar", operation, str(package), *members])


def write_ar_member(archive, name, data):
    # Debian requires the common ar format without a symbol or long-name table.
    header = f"{name:<16}{0:<12}{0:<6}{0:<6}{'100644':<8}{len(data):<10}`\n"
    archive.write(header.encode("ascii"))
    archive.write(data)
    if len(data) % 2:
        archive.write(b"\n")


def compress_deb(package):
    members = tuple(ar_output(package, "-t").decode("ascii").splitlines())
    if members != DEB_MEMBERS:
        raise ValueError(f"{package.name}: unexpected archive members {members}")

    payload = gzip.decompress(ar_output(package, "-p", "data.tar.gz"))
    with tempfile.TemporaryDirectory(prefix=".deb-", dir=package.parent) as directory:
        candidate = Path(directory) / package.name
        with candidate.open("wb") as archive:
            archive.write(b"!<arch>\n")
            for member in DEB_MEMBERS[:2]:
                write_ar_member(archive, member, ar_output(package, "-p", member))
            write_ar_member(archive, "data.tar.xz", lzma.compress(payload, preset=6))
        original_size = package.stat().st_size
        compressed_size = candidate.stat().st_size
        if compressed_size >= original_size:
            print(f"{package.name}: gzip retained ({original_size:,} bytes)", flush=True)
            return
        candidate.chmod(package.stat().st_mode & 0o777)
        os.replace(candidate, package)
    print(f"{package.name}: {original_size:,} -> {compressed_size:,} bytes (XZ)", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new or empty directory for the installers")
    args = parser.parse_args()
    if sys.platform != "darwin":
        parser.error("building the macOS disk images requires macOS")
    output = args.output.resolve()
    if output.exists() and (not output.is_dir() or any(output.iterdir())):
        parser.error(f"output must be new or empty: {output}")

    root = Path(__file__).resolve().parents[1]
    subprocess.run(
        ["go", "tool", "mygo", "build", "-platform", PLATFORMS, "-o", str(output)],
        cwd=root, check=True,
    )
    for architecture in ("amd64", "arm64"):
        packages = sorted((output / f"linux-{architecture}").glob("*.deb"))
        if len(packages) != 1:
            raise ValueError(f"expected one Debian package for {architecture}, found {len(packages)}")
        compress_deb(packages[0])


if __name__ == "__main__":
    main()
