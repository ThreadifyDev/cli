#!/usr/bin/env python3
"""Verify and execute a native CLI release archive with isolated local config."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import zipfile


def verify_archive(archive):
    checksums = dict(line.split(maxsplit=1)[::-1] for line in
                     (archive.parent / "checksums.txt").read_text().splitlines())
    if hashlib.sha256(archive.read_bytes()).hexdigest() != checksums.get(archive.name):
        raise ValueError("archive checksum mismatch")
    binary = "threadify.exe" if archive.suffix == ".zip" else "threadify"
    expected = {
        binary,
        "CLI.md",
        "skills/cli-guidance/SKILL.md",
        "skills/cli-guidance/references/commands.md",
        "skills/connector-guidance/SKILL.md",
        "skills/job-design/SKILL.md",
        "skills/otel-guidance/SKILL.md",
        "skills/otel-guidance/references/attributes.md",
        "skills/process-audit/SKILL.md",
        "skills/process-design/SKILL.md",
        "skills/profile-design/SKILL.md",
        "skills/repo-inspection/SKILL.md",
        "skills/rulebook-design/SKILL.md",
        "skills/rulebook-design/references/graphql.md",
        "skills/rulebook-design/references/wait-for.md",
        "skills/sdk-guidance/SKILL.md",
        "skills/sdk-guidance/references/browser.md",
        "skills/sdk-guidance/references/connect.md",
        "skills/sdk-guidance/references/gates-and-waits.md",
        "skills/sdk-guidance/references/record-steps.md",
        "skills/sdk-guidance/references/threads-and-refs.md",
        "skills/sdk-guidance/references/triggered-steps.md",
        "skills/sdk-guidance/references/types-go.txt",
        "skills/sdk-guidance/references/types-python.pyi",
        "skills/sdk-guidance/references/types-typescript.d.ts",
        "skills/thread-analysis/SKILL.md",
        "skills/thread-analysis/references/graphql.md",
    }
    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive) as source:
            if set(source.namelist()) != expected or len(source.namelist()) != len(expected):
                raise ValueError("unexpected archive files")
            return binary, source.read(binary)
    with tarfile.open(archive) as source:
        members = source.getmembers()
        if {item.name for item in members} != expected or len(members) != len(expected) or not all(item.isfile() for item in members):
            raise ValueError("unexpected archive files")
        if source.getmember(binary).mode & 0o111 == 0:
            raise ValueError("binary is not executable")
        return binary, source.extractfile(binary).read()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    args = parser.parse_args()
    name, data = verify_archive(args.archive)
    with tempfile.TemporaryDirectory(prefix="threadify CLI smoke ") as temporary:
        root = Path(temporary)
        executable = root / name
        executable.write_bytes(data)
        executable.chmod(0o755)
        config = root / "config with spaces" / "cli.yaml"
        env = {key: value for key, value in os.environ.items() if not key.startswith("THREADIFY_")}
        home = root / "home"
        codex_home = root / "codex-home"
        env.update(THREADIFY_CLI_CONFIG=str(config), CI="true", HOME=str(home),
                   USERPROFILE=str(home), CODEX_HOME=str(codex_home))

        def run(*command, input=None, success=True):
            result = subprocess.run([str(executable), *command], input=input, env=env,
                                    text=True, capture_output=True, timeout=10)
            if (result.returncode == 0) != success:
                raise AssertionError(f"unexpected CLI result: {result.stderr}")
            return result.stdout

        assert run("--version").strip() == f"threadify {args.version} ({args.commit})"
        assert "threadify help all" in run("--help")
        assert "rulebooks create" in run("help", "all")
        assert "login" in run()
        installed = json.loads(run("skills", "install", "--agent", "all", "--json"))
        assert {item["agent"] for item in installed["installations"]} == {"claude", "codex", "copilot", "cursor"}
        assert all(item["status"] == "installed" for item in installed["installations"])
        assert (home / ".claude/skills/cli-guidance/SKILL.md").is_file()
        assert (home / ".claude/skills/cli-guidance/references/commands.md").is_file()
        assert (home / ".claude/skills/rulebook-design/SKILL.md").is_file()
        assert (home / ".claude/skills/profile-design/SKILL.md").is_file()
        assert (home / ".claude/skills/sdk-guidance/references/record-steps.md").is_file()
        assert (home / ".claude/skills/sdk-guidance/references/types-python.pyi").is_file()
        assert (home / ".claude/skills/job-design/SKILL.md").is_file()
        assert (home / ".claude/skills/connector-guidance/SKILL.md").is_file()
        assert (home / ".copilot/skills/cli-guidance/SKILL.md").is_file()
        assert (home / ".cursor/skills/cli-guidance/SKILL.md").is_file()
        assert (codex_home / "skills/cli-guidance/SKILL.md").is_file()
        repeated = json.loads(run("skills", "install", "--agent", "all", "--json"))
        assert all(item["status"] == "unchanged" for item in repeated["installations"])
        run("config", "set", "api-url", "https://engine.example.test/prefix")
        run("config", "set", "--api-key-stdin", input="smoke-secret\n")
        assert run("config", "get", "api-url").strip() == "https://engine.example.test/prefix"
        shown = json.loads(run("config", "show", "--json"))
        assert shown["api_key"] == "[redacted]"
        # Exercise atomic replacement on Windows too; replacing config must work.
        run("config", "set", "api-url", "https://other.example.test")
        assert not json.loads(run("config", "show", "--json")).get("api_key")
        if os.name != "nt":
            assert config.stat().st_mode & 0o777 == 0o600
        run("does-not-exist", "list", success=False)
        run("serve", "--config", "config.yaml", success=False)
    print(f"Native CLI smoke passed: {args.archive.name}")


if __name__ == "__main__":
    main()
