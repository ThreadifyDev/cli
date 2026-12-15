"""Choose native smoke runners. The bundle always builds every platform."""
import json
import os
import re
import subprocess


# Packaging, entry points, platform-dependent code and the files exercised by
# the CLI's native config, login, installation and helper-process checks.
MAC_PATHS = (
    ".github/", "install.sh", "Makefile", "go.mod", "go.sum", "cmd/", "skills/bundle.go",
    "otel/go.mod", "otel/go.sum", "otel/cmd/", "otel/internal/config/",
    "internal/cli/cli.go", "internal/cli/config.go", "internal/cli/login.go",
    "internal/cli/otel.go", "internal/cli/skills.go",
    "*darwin*", "*macos*", "*arm64*", "*unix*", "platform/", "*/platform/*",
)


def needs_mac(event, ref_type, base):
    # Release tags, manual checks and unknown history always get full coverage.
    if ref_type != "branch" or event not in ("push", "pull_request"):
        return True
    if not re.fullmatch(r"[a-f0-9]{40}", base) or base == "0" * 40:
        return True
    # HEAD is the tested merge on a PR. Include both sides of renames and all
    # commits of a push. A missing base or any other git error schedules a Mac.
    diff = ["git", "diff", "--quiet", "--no-renames"]
    if subprocess.run([*diff, base, "HEAD", "--", *MAC_PATHS], stderr=subprocess.PIPE).returncode != 0:
        return True
    # Catch new platform branches in otherwise platform-independent Go files.
    return subprocess.run([*diff, "-G", "GOOS|GOARCH|//go:build|// \\+build|darwin|syscall",
                           base, "HEAD", "--", "*.go"]).returncode != 0


def smoke_matrix(mac):
    runners = [
        {"runner": "ubuntu-latest", "platform": "linux_amd64", "extension": "tar.gz"},
        {"runner": "windows-latest", "platform": "windows_amd64", "extension": "zip"},
    ]
    if mac:
        runners.append({"runner": "macos-15", "platform": "darwin_arm64", "extension": "tar.gz"})
    return {"include": runners}


if __name__ == "__main__":
    mac = needs_mac(os.environ["GITHUB_EVENT_NAME"], os.getenv("GITHUB_REF_TYPE"), os.getenv("BASE_SHA", ""))
    print(f"matrix={json.dumps(smoke_matrix(mac))}")
