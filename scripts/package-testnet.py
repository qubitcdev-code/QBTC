#!/usr/bin/env python3
"""Build an operator archive from one QBTC source commit."""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile


TOOLCHAIN = "go1.27.4"
TARGETS = ("linux-amd64", "darwin-arm64")
LEGACY_PACKAGE_FILES = {
    "LICENSE": "LICENSE",
    "docs/testnet-package.md": "docs/testing/testnet-package.md",
    "docs/testnet-observer.md": "docs/testing/testnet-observer.md",
    "docs/testnet-transfer.md": "docs/testing/testnet-transfer.md",
    "docs/testnet-validator.md": "docs/testing/testnet-validator.md",
}
V2_MANIFEST = "genesis/testdata/devnet-v2.json"
TRANSFER_COLLECTOR = "scripts/collect-testnet-transfer.py"
GENESIS_ASSEMBLER = "scripts/assemble-testnet-genesis.py"
GENESIS_GUIDES = (
    "docs/testing/testnet-shared-genesis.md",
    "docs/testing/testnet-deployment-measurements.md",
)
LEGACY_VERSION_PREFIX = "v0.1.0-testnet."


def operator_files(source):
    paths = LEGACY_PACKAGE_FILES
    if (source / V2_MANIFEST).is_file():
        # Preserve source-relative links in the v2 guides.
        paths = {path: path for path in LEGACY_PACKAGE_FILES.values()}
        paths[V2_MANIFEST] = V2_MANIFEST
        paths[TRANSFER_COLLECTOR] = TRANSFER_COLLECTOR
        # Earlier signed wire v2 source revisions predate shared genesis assembly.
        if (source / GENESIS_ASSEMBLER).is_file():
            paths.update((path, path) for path in (GENESIS_ASSEMBLER, *GENESIS_GUIDES))
    return {relative: ((source / original).read_bytes(), 0o644) for relative, original in paths.items()}


def export_source(root, revision, directory):
    archive = directory.parent / "source.tar"
    with archive.open("wb") as stream:
        subprocess.run(["git", "archive", "--format=tar", revision], cwd=root, stdout=stream, check=True)
    with tarfile.open(archive) as source:
        for member in source.getmembers():
            path = Path(member.name)
            if path.is_absolute() or ".." in path.parts or not (member.isfile() or member.isdir()):
                raise SystemExit("Git source archive contains an unsupported entry.")
        source.extractall(directory)


def build_node(source, target, version, revision, binary):
    system, architecture = target.split("-")
    environment = os.environ.copy()
    environment.update({
        "CGO_ENABLED": "0",
        "GO111MODULE": "on",
        "GOARCH": architecture,
        "GOARM64": "v8.0",
        "GOAMD64": "v1",
        "GOENV": "off",
        "GOEXPERIMENT": "",
        "GOFLAGS": "",
        "GOOS": system,
        "GOTOOLCHAIN": TOOLCHAIN,
        "GOWORK": "off",
    })
    settings = f"-s -w -X main.buildVersion={version} -X main.buildRevision={revision}"
    subprocess.run(["go", "mod", "download"], env=environment, cwd=source, check=True)
    subprocess.run(["go", "mod", "verify"], env=environment, cwd=source, check=True)
    subprocess.run(
        ["go", "build", "-buildvcs=false", "-trimpath", "-mod=readonly", "-ldflags", settings,
         "-o", str(binary), "./cmd/qbtc-node"],
        env=environment, cwd=source, check=True,
    )
    return third_party_files(source, environment)


def third_party_files(source, environment):
    template = '{{with .Module}}{{if not .Main}}{{.Path}}{{"\t"}}{{.Dir}}{{end}}{{end}}'
    dependencies = subprocess.check_output(
        ["go", "list", "-mod=readonly", "-deps", "-f", template, "./cmd/qbtc-node"],
        env=environment, cwd=source, text=True,
    )
    modules = dict(line.split("\t", 1) for line in dependencies.splitlines() if line)
    goroot = subprocess.check_output(["go", "env", "GOROOT"], env=environment, text=True).strip()
    modules["go-toolchain"] = goroot
    notices = {}
    for module, directory in sorted(modules.items()):
        root = Path(directory)
        for file in sorted(root.iterdir()):
            if file.is_file() and re.fullmatch(r"(LICENSE|COPYING|COPYRIGHT|NOTICE)([._-].+)?", file.name, re.IGNORECASE):
                notices[f"licenses/{module}/{file.name}"] = (file.read_bytes(), 0o644)
    return notices


def write_archive(destination, name, files):
    with tarfile.open(destination, "w", format=tarfile.USTAR_FORMAT) as bundle:
        for relative, (data, mode) in sorted(files.items()):
            entry = tarfile.TarInfo(f"{name}/{relative}")
            entry.size = len(data)
            entry.mode = mode
            bundle.addfile(entry, io.BytesIO(data))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="package version, for example v0.2.0-testnet.1")
    parser.add_argument("--source", default="HEAD", help="source Git revision")
    parser.add_argument("--target", required=True, choices=TARGETS)
    parser.add_argument("--output", required=True, type=Path)
    options = parser.parse_args()
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+-testnet\.[0-9]+", options.version):
        parser.error("expected a version of the form vMAJOR.MINOR.PATCH-testnet.NUMBER")
    if len(options.version) > 32:
        parser.error("package version must fit in 32 characters")
    root = Path(__file__).resolve().parent.parent
    revision = subprocess.check_output(
        ["git", "rev-parse", "--verify", "--end-of-options", f"{options.source}^{{commit}}"],
        cwd=root, text=True,
    ).strip()

    name = f"qbtc-node-{options.version}-{options.target}"
    destination = options.output.resolve()
    archive = destination / f"{name}.tar"
    checksum = destination / f"{archive.name}.sha256"
    with tempfile.TemporaryDirectory(prefix="qbtc-package-") as scratch:
        temporary = Path(scratch)
        source = temporary / "source"
        export_source(root, revision, source)
        if (source / V2_MANIFEST).is_file() and options.version.startswith(LEGACY_VERSION_PREFIX):
            parser.error("the v0.1.0-testnet version series is reserved for wire v1")
        destination.mkdir(parents=True, exist_ok=True)
        binary = temporary / "qbtc-node"
        files = build_node(source, options.target, options.version, revision, binary)
        files.update(operator_files(source))
        manifest = {"version": options.version, "revision": revision, "target": options.target, "go": TOOLCHAIN}
        files["BUILD-INFO.json"] = ((json.dumps(manifest, indent=2) + "\n").encode(), 0o644)
        files["qbtc-node"] = (binary.read_bytes(), 0o755)

        # Publish complete files to the output directory after a successful build.
        with tempfile.TemporaryDirectory(prefix=".qbtc-package-", dir=destination) as staging:
            staged = Path(staging) / archive.name
            write_archive(staged, name, files)
            digest = hashlib.sha256(staged.read_bytes()).hexdigest()
            staged_checksum = Path(staging) / checksum.name
            staged_checksum.write_text(f"{digest}  {archive.name}\n", encoding="ascii")
            staged.replace(archive)
            staged_checksum.replace(checksum)
    print(archive)
    print(checksum)


if __name__ == "__main__":
    main()
