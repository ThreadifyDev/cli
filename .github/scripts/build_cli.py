#!/usr/bin/env python3
"""Build only the client dependency graph and package the three supported hosts."""
import argparse
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[2]
MODULE = ROOT
TARGETS = (("darwin", "arm64"), ("linux", "amd64"), ("windows", "amd64"))
VERSION = re.compile(r"(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-dev\.[0-9a-f]{12})?\Z")


def package(binary, output, version, system, arch):
    extension = "zip" if system == "windows" else "tar.gz"
    archive = output / f"threadify-cli_{version}_{system}_{arch}.{extension}"
    files = [(binary, binary.name), (ROOT / "README.md", "CLI.md")]
    skill_root = ROOT / "skills"
    skill_suffixes = (".md", ".d.ts", ".pyi", ".txt")
    files += [(source, source.relative_to(ROOT).as_posix())
              for source in sorted(skill_root.rglob("*"))
              if source.is_file() and source.name.endswith(skill_suffixes)]
    if extension == "zip":
        with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as stream:
            for source, name in files:
                stream.write(source, name)
    else:
        with tarfile.open(archive, "w:gz") as stream:
            for source, name in files:
                stream.add(source, arcname=name, recursive=False)
    return archive


def package_otel(binary, output, version, system, arch):
    extension = "zip" if system == "windows" else "tar.gz"
    archive = output / f"threadify-otel_{version}_{system}_{arch}.{extension}"
    if extension == "zip":
        with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as stream:
            stream.write(binary, binary.name)
    else:
        with tarfile.open(archive, "w:gz") as stream:
            stream.add(binary, arcname=binary.name, recursive=False)
    return archive


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="1.2.3 or 0.0.0-dev.<12 hex characters>")
    parser.add_argument("--commit", required=True, help="40-character Git commit hash")
    parser.add_argument("--output", type=Path, default=ROOT / "dist-cli")
    args = parser.parse_args()
    if not VERSION.fullmatch(args.version) or not re.fullmatch(r"[0-9a-f]{40}", args.commit):
        parser.error("invalid version or commit")
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    if any(output.iterdir()):
        parser.error("output directory must be empty; use --output with a fresh directory")
    env = dict(os.environ, CGO_ENABLED="0", GOMAXPROCS="2", GOFLAGS="-p=2")
    dependencies = subprocess.check_output(["go", "list", "-deps", "./cmd/threadify-cli"], cwd=MODULE, env=env, text=True)
    for unwanted in ("github.com/nats-io/", "github.com/jackc/pgx/", "github.com/gin-gonic/", "github.com/99designs/", "github.com/spf13/viper", "github.com/threadify/engine/internal/app", "github.com/gorilla/websocket"):
        if unwanted in dependencies:
            raise SystemExit(f"client-only build unexpectedly imports {unwanted}")
    otel_module = MODULE / "otel"
    if otel_module.is_dir():
        otel_dependencies = subprocess.check_output(["go", "list", "-deps", "./cmd/threadify-otel"], cwd=otel_module, env=env, text=True)
        for unwanted in ("github.com/gorilla/websocket",):
            if unwanted in otel_dependencies:
                raise SystemExit(f"threadify-otel build unexpectedly imports {unwanted}")
    archives = []
    with tempfile.TemporaryDirectory(prefix="threadify-cli-build-") as temporary:
        for system, arch in TARGETS:
            binary = Path(temporary) / ("threadify.exe" if system == "windows" else "threadify")
            subprocess.run(["go", "build", "-trimpath", "-ldflags",
                            f"-s -w -X main.version={args.version} -X main.commit={args.commit}",
                            "-o", str(binary), "./cmd/threadify-cli"], cwd=MODULE,
                           env=dict(env, GOOS=system, GOARCH=arch), check=True)
            binary.chmod(0o755)
            archive = package(binary, output, args.version, system, arch)
            archives.append(archive)
            print(f"Packaged {archive.name} ({archive.stat().st_size:,} bytes)", flush=True)

            if otel_module.is_dir():
                otel_binary = Path(temporary) / ("threadify-otel.exe" if system == "windows" else "threadify-otel")
                subprocess.run(["go", "build", "-trimpath", "-ldflags",
                                f"-s -w -X main.version={args.version}",
                                "-o", str(otel_binary), "./cmd/threadify-otel"], cwd=otel_module,
                               env=dict(env, GOOS=system, GOARCH=arch), check=True)
                otel_binary.chmod(0o755)
                otel_archive = package_otel(otel_binary, output, args.version, system, arch)
                archives.append(otel_archive)
                print(f"Packaged {otel_archive.name} ({otel_archive.stat().st_size:,} bytes)", flush=True)
    checksums = "".join(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n" for path in archives)
    (output / "checksums.txt").write_text(checksums, encoding="utf-8")


if __name__ == "__main__":
    main()
