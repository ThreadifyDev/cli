"""Test native smoke selection, release file allowlists and archive checksums."""
import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
import zipfile

import build_cli
from plan_cli_smoke import needs_mac, smoke_matrix
from smoke_cli import verify_archive


class NativeSmokeTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(temp.name)
        self.git("init", "-q")
        self.git("config", "user.name", "Smoke test")
        self.git("config", "user.email", "smoke@example.test")
        self.base = self.commit("README.md", "guide")

    def git(self, *args):
        return subprocess.check_output(["git", *args], text=True).strip()

    def commit(self, path, content="package cli"):
        file = Path(path)
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(content + "\n")
        self.git("add", "-A")
        self.git("commit", "-qm", path)
        return self.git("rev-parse", "HEAD")

    def test_ordinary_push_and_pr_still_smoke_linux_and_windows(self):
        self.commit("README.md", "updated guide")
        self.commit("internal/cli/profiles.go")
        for event in ("push", "pull_request"):
            self.assertFalse(needs_mac(event, "branch", self.base))
        self.assertEqual({job["platform"] for job in smoke_matrix(False)["include"]},
                         {"linux_amd64", "windows_amd64"})

    def test_release_manual_and_missing_history_get_all_platforms(self):
        self.assertTrue(needs_mac("push", "tag", self.base))
        self.assertTrue(needs_mac("workflow_dispatch", "branch", self.base))
        for base in ("", "0" * 40, "a" * 40):
            self.assertTrue(needs_mac("push", "branch", base))
        self.assertEqual({job["platform"]: job["runner"] for job in smoke_matrix(True)["include"]},
                         {"linux_amd64": "ubuntu-latest", "windows_amd64": "windows-latest",
                          "darwin_arm64": "macos-15"})

    def test_platform_and_packaging_changes_request_mac(self):
        for path in ("install.sh", ".github/scripts/build_cli.py", "go.mod", "internal/cli/login.go",
                     "internal/cli/skills.go", "otel/cmd/threadify-otel/main.go", "internal/os/file_darwin.go"):
            with self.subTest(path=path):
                head = self.commit(path)
                self.assertTrue(needs_mac("pull_request", "branch", self.base))
                self.base = head

    def test_platform_branch_added_or_removed_in_an_ordinary_file(self):
        path = "internal/cli/profiles.go"
        base = self.commit(path)
        change = self.commit(path, "package cli\nvar platform = runtime.GOOS")
        self.commit("README.md", "updated guide")
        self.assertTrue(needs_mac("push", "branch", base))
        self.commit(path)
        self.assertTrue(needs_mac("push", "branch", change))

    def test_rename_out_of_platform_path_requests_mac(self):
        base = self.commit("file_darwin.go")
        Path("file_darwin.go").rename("file.go")
        self.commit("file.go")
        self.assertTrue(needs_mac("push", "branch", base))


class CLIPackagingTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="cli package test ")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)

    def create(self, system="linux", arch="amd64"):
        binary = self.root / ("threadify.exe" if system == "windows" else "threadify")
        binary.write_bytes(b"test client executable")
        binary.chmod(0o755)
        archive = build_cli.package(binary, self.root, "1.2.3", system, arch)
        self.checksum(archive)
        return archive

    def checksum(self, archive):
        (self.root / "checksums.txt").write_text(f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n")

    def test_three_platform_archives_contain_only_reviewed_files(self):
        for system, arch in build_cli.TARGETS:
            with self.subTest(system=system):
                archive = self.create(system, arch)
                name, data = verify_archive(archive)
                self.assertEqual(name, "threadify.exe" if system == "windows" else "threadify")
                self.assertEqual(data, b"test client executable")

    def test_corruption_is_rejected_before_execution(self):
        archive = self.create()
        archive.write_bytes(archive.read_bytes() + b"corruption")
        with self.assertRaisesRegex(ValueError, "checksum"):
            verify_archive(archive)

    def test_extra_files_are_rejected_even_with_valid_checksum(self):
        archive = self.create("windows")
        with zipfile.ZipFile(archive, "a") as source:
            source.writestr(".env", "should not ship")
        self.checksum(archive)
        with self.assertRaisesRegex(ValueError, "unexpected archive files"):
            verify_archive(archive)

    def test_version_cannot_inject_paths_or_linker_flags(self):
        for version in ("1.2.3/path", "01.2.3", "1.2.3 -X malicious", "cli-v1.2.3", "1.2.3\n"):
            self.assertIsNone(build_cli.VERSION.fullmatch(version))
        for version in ("1.2.3", "0.0.0-dev.0123456789ab"):
            self.assertIsNotNone(build_cli.VERSION.fullmatch(version))


if __name__ == "__main__":
    unittest.main()
