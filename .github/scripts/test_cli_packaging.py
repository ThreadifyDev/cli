"""Exercise the release file allowlist and checksum verification with real archives."""
import hashlib
from pathlib import Path
import tempfile
import unittest
import zipfile

import build_cli
from smoke_cli import verify_archive


class CLIPackagingTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="cli package test ")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)

    def create(self, system="linux", arch="amd64"):
        binary = self.root / ("threadify-cli.exe" if system == "windows" else "threadify-cli")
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
                self.assertEqual(name, "threadify-cli.exe" if system == "windows" else "threadify-cli")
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
