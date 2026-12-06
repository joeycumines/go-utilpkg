"""Exercise archive creation with real tools and isolated transport stand-ins.

Docker's stand-in extracts the archive and runs the actual container shell
payload locally. SSH's stand-in records the three protocol phases and their
payloads; it does not execute PowerShell or claim to test a Windows host.
"""

import base64
import io
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest


HERE = Path(__file__).resolve().parent
REAL_TOOLS = {name: shutil.which(name) for name in ("git", "perl", "tar")}


def extract_linux_tar():
    """Extract stdin literally like GNU tar in the Linux container.

    macOS bsdtar silently consumes "._*" archive members as AppleDouble
    metadata during extraction even when they are ordinary tar entries.
    """
    kwargs = {"filter": "fully_trusted"} if hasattr(tarfile, "fully_trusted_filter") else {}
    with tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as archive:
        archive.extractall(".", **kwargs)
    return 0


def transport(kind, args):
    root = Path(os.environ["PLATFORM_TEST_ROOT"])
    with (root / "transport.jsonl").open("a") as output:
        output.write(json.dumps([kind, args]) + "\n")
    if kind == "docker":
        archive = sys.stdin.buffer.read()
        (root / "archive.tar").write_bytes(archive)
        # Keep the container's script and positional arguments, substituting
        # only the isolated /src directory and Linux GNU tar extraction.
        script = args[8].replace("/src", shlex.quote(str(root / "src")))
        tar_cmd = "tar --warning=no-unknown-keyword -xf -"
        if tar_cmd not in script:
            raise AssertionError("unexpected container tar command: " + script)
        extract_cmd = " ".join(map(shlex.quote, [sys.executable, str(Path(__file__).resolve()), "--extract"]))
        script = script.replace(tar_cmd, extract_cmd, 1)
        return subprocess.run(["sh", "-c", script, *args[9:]], input=archive).returncode
    command = args[-1]
    if "-EncodedCommand " in command:
        script = base64.b64decode(command.split()[-1]).decode("utf-16le")
        if "New-Item" in script:
            print("C:/Temp/platform-test\n/mnt/c/Temp/platform-test")
            return 0
        (root / "execute.ps1").write_text(script)
        return int(os.environ.get("PLATFORM_TEST_REMOTE_STATUS", "0"))
    if "wsl.exe" in command:
        (root / "archive.tar").write_bytes(sys.stdin.buffer.read())
        return int(os.environ.get("PLATFORM_TEST_TRANSFER_STATUS", "0"))
    if "Remove-Item" in command:
        (root / "remote-cleaned").touch()
        return 0
    raise AssertionError("unexpected SSH command: " + command)


def tool(name, args):
    status = subprocess.run([os.environ["PLATFORM_TEST_REAL_" + name.upper()], *args]).returncode
    is_producer = name != "git" or args[0] == "ls-files"
    if name == "tar":
        is_producer = "--null" in args
    if is_producer and os.environ.get("PLATFORM_TEST_FAIL") == name:
        # Even valid output must not hide a producer's nonzero status.
        return 71
    return status


class PlatformArchiveTest(unittest.TestCase):
    def setUp(self):
        self.env = os.environ.copy()
        for key in tuple(self.env):
            if key.startswith("GIT_") or key in ("GO_IMAGE", "GO_MOD_VOLUME"):
                del self.env[key]
        self.env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
        self.temporary = tempfile.TemporaryDirectory(prefix="platform-archive-test-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.repo = self.root / "repository with spaces"
        (self.repo / "hack").mkdir(parents=True)
        for name in ("run-on-linux.sh", "run-on-windows.sh", "archive-worktree.sh"):
            source = HERE / name
            if source.exists():
                shutil.copyfile(source, self.repo / "hack" / name)
        (self.repo / "go.work").write_text("go 1.27.4\n")
        (self.repo / "Makefile").write_text('all:\n\t@printf default > "$$PLATFORM_TEST_COMMAND_OUTPUT"\n')
        (self.repo / "tracked").write_text("index bytes\n")
        (self.repo / "deleted").touch()
        (self.repo / ".gitignore").write_text("ignored\n")
        subprocess.run([REAL_TOOLS["git"], "init", "-q", str(self.repo)], env=self.env, check=True)
        subprocess.run([REAL_TOOLS["git"], "-C", str(self.repo), "add", "."], env=self.env, check=True)
        (self.repo / "tracked").write_text("working tree bytes\n")
        (self.repo / "deleted").unlink()
        (self.repo / "ignored").touch()
        (self.repo / "new file\nwith newline").write_text("untracked\n")
        (self.repo / "-literal-option").write_text("literal\n")
        self.staging = self.root / "staging"
        self.staging.mkdir()
        shim = self.root / "bin"
        shim.mkdir()
        for name in (*REAL_TOOLS, "docker", "ssh"):
            path = shim / name
            mode = "--tool" if name in REAL_TOOLS else "--transport"
            path.write_text("#!/bin/sh\nexec " + " ".join(map(shlex.quote, [sys.executable, str(Path(__file__).resolve()), mode, name])) + ' "$@"\n')
            path.chmod(0o755)
        self.env.update({
            "PATH": str(shim) + os.pathsep + os.environ["PATH"],
            "TMPDIR": str(self.staging),
            "PLATFORM_TEST_ROOT": str(self.root),
            "PLATFORM_TEST_COMMAND_OUTPUT": str(self.root / "command-output"),
            **{"PLATFORM_TEST_REAL_" + name.upper(): path for name, path in REAL_TOOLS.items()},
        })

    def run_helper(self, platform="linux", args=(), cwd=None):
        for name in ("archive.tar", "transport.jsonl", "execute.ps1", "remote-cleaned", "command-output"):
            (self.root / name).unlink(missing_ok=True)
        shutil.rmtree(self.root / "src", ignore_errors=True)
        command = ["sh", str(self.repo / "hack" / ("run-on-" + platform + ".sh"))]
        if platform == "windows":
            command.append("test-host")
        result = subprocess.run([*command, *args], cwd=cwd or self.repo, env=self.env, capture_output=True, timeout=20)
        self.assertEqual(list(self.staging.iterdir()), [], "local archive staging was not cleaned up")
        return result

    def calls(self):
        path = self.root / "transport.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def assert_no_transfer(self, platform):
        if platform == "linux":
            self.assertEqual(self.calls(), [], "Docker started before archive creation succeeded")
        else:
            self.assertTrue((self.root / "remote-cleaned").exists(), "remote setup was not cleaned up")
            self.assertFalse(any("wsl.exe" in args[-1] for _, args in self.calls()), "SSH transferred an unverified archive")
            self.assertFalse((self.root / "execute.ps1").exists(), "remote execution started after archive failure")

    def test_producer_failures_prevent_transfer(self):
        for platform in ("linux", "windows"):
            for producer in REAL_TOOLS:
                with self.subTest(platform=platform, producer=producer):
                    self.env["PLATFORM_TEST_FAIL"] = producer
                    result = self.run_helper(platform)
                    self.assertNotEqual(result.returncode, 0, result.stderr.decode())
                    self.assert_no_transfer(platform)

    def test_unreadable_file_prevents_transfer(self):
        source = self.repo / "required-test"
        source.write_text("a required test must not silently disappear\n")
        source.chmod(0)
        self.addCleanup(source.chmod, 0o600)
        if os.access(source, os.R_OK):
            self.skipTest("this user can read chmod(000) files")
        for platform in ("linux", "windows"):
            with self.subTest(platform=platform):
                result = self.run_helper(platform)
                self.assertNotEqual(result.returncode, 0, result.stderr.decode())
                self.assert_no_transfer(platform)

    def test_snapshot_preserves_worktree_names_and_links(self):
        (self.repo / "live-link").symlink_to("tracked")
        (self.repo / "broken-link").symlink_to("missing")
        for platform in ("linux", "windows"):
            with self.subTest(platform=platform):
                result = self.run_helper(platform)
                self.assertEqual(result.returncode, 0, result.stderr.decode())
                data = (self.root / "archive.tar").read_bytes()
                if platform == "windows":
                    self.assertEqual(data[:2], b"\x1f\x8b", "Windows transfer lost gzip compression")
                with tarfile.open(fileobj=io.BytesIO(data)) as archive:
                    names = set(archive.getnames())
                    self.assertTrue({"tracked", "new file\nwith newline", "-literal-option", "live-link", "broken-link"} <= names)
                    self.assertTrue({"deleted", "ignored", ".git"}.isdisjoint(names))
                    self.assertEqual(archive.extractfile("tracked").read(), b"working tree bytes\n")
                    self.assertEqual(archive.getmember("broken-link").linkname, "missing")

    def test_unreadable_directory_prevents_transfer(self):
        folder = self.repo / "unreadable-directory"
        folder.mkdir()
        (folder / "required-test").touch()
        self.addCleanup(folder.chmod, 0o700)
        for tracked in (False, True):
            if tracked:
                subprocess.run([REAL_TOOLS["git"], "-C", str(self.repo), "add", str(folder)], env=self.env, check=True)
            folder.chmod(0)
            if os.access(folder, os.R_OK | os.X_OK):
                self.skipTest("this user can read chmod(000) directories")
            for platform in ("linux", "windows"):
                with self.subTest(platform=platform, tracked=tracked):
                    result = self.run_helper(platform)
                    self.assertNotEqual(result.returncode, 0, result.stderr.decode())
                    self.assert_no_transfer(platform)
            folder.chmod(0o700)

    def test_relative_tmpdir_inside_repository(self):
        self.staging = self.repo / "temporary files"
        self.staging.mkdir()
        self.env["TMPDIR"] = "temporary files"
        for platform in ("linux", "windows"):
            with self.subTest(platform=platform):
                result = self.run_helper(platform)
                self.assertEqual(result.returncode, 0, result.stderr.decode())
                with tarfile.open(self.root / "archive.tar") as archive:
                    self.assertFalse(any(name.startswith("temporary files/") for name in archive.getnames()))

    def test_linux_default_command_and_exit_status(self):
        result = self.run_helper()
        self.assertEqual(result.returncode, 0, result.stderr.decode())
        self.assertEqual((self.root / "command-output").read_text(), "default")
        self.assertEqual(self.calls()[0][1][5], "golang:1.27.4")
        self.assertEqual(self.run_helper(args=("sh", "-c", "exit 23")).returncode, 23)

    def test_linux_arguments_and_overrides(self):
        self.env.update(GO_IMAGE="custom-image:tag", GO_MOD_VOLUME="custom-cache")
        values = ["", "two words", "$(touch should-not-exist)", "'\";*", "line\nbreak"]
        args = ["sh", "-c", 'printf "%s\\0" "$@" > "$PLATFORM_TEST_COMMAND_OUTPUT"', "command", *values]
        result = self.run_helper(args=args)
        self.assertEqual(result.returncode, 0, result.stderr.decode())
        request = self.calls()[0][1]
        self.assertEqual(request[:8], ["run", "--rm", "-i", "-v", "custom-cache:/go/pkg/mod", "custom-image:tag", "sh", "-c"])
        self.assertEqual(request[9:], ["run-on-linux", *args])
        self.assertEqual((self.root / "command-output").read_bytes(), ("\0".join(values) + "\0").encode())

    def test_linux_appledouble_rejection(self):
        (self.repo / "._unexpected").touch()
        result = self.run_helper()
        self.assertEqual(result.returncode, 2, result.stderr.decode())
        self.assertIn(b"AppleDouble file in archive", result.stderr)
        self.assertFalse((self.root / "command-output").exists())

    def test_windows_arguments_and_exit_status(self):
        args = ["command", "", "two words", "'\";*", "line\nbreak"]
        self.env["PLATFORM_TEST_REMOTE_STATUS"] = "23"
        result = self.run_helper("windows", args)
        self.assertEqual(result.returncode, 23, result.stderr.decode())
        payload = (self.root / "execute.ps1").read_text()
        encoded = base64.b64encode(("\0".join(args) + "\0").encode()).decode()
        self.assertIn("$b64Args = '" + encoded + "';", payload)
        self.assertEqual(len(self.calls()), 3)
        self.assertFalse((self.root / "remote-cleaned").exists(), "normal execution redundantly cleaned the remote workspace")

    def test_windows_transfer_failure_cleans_up(self):
        self.env["PLATFORM_TEST_TRANSFER_STATUS"] = "74"
        result = self.run_helper("windows")
        self.assertEqual(result.returncode, 74, result.stderr.decode())
        self.assertTrue((self.root / "remote-cleaned").exists())
        self.assertFalse((self.root / "execute.ps1").exists())

    def test_windows_uses_callers_repository(self):
        other = self.root / "other-repository"
        other.mkdir()
        (other / "source").write_text("another repository\n")
        subprocess.run([REAL_TOOLS["git"], "init", "-q", str(other)], env=self.env, check=True)
        result = self.run_helper("windows", cwd=other)
        self.assertEqual(result.returncode, 0, result.stderr.decode())
        with tarfile.open(self.root / "archive.tar") as archive:
            self.assertEqual(archive.getnames(), ["source"])


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "--extract":
        sys.exit(extract_linux_tar())
    if len(sys.argv) > 1 and sys.argv[1] == "--transport":
        sys.exit(transport(sys.argv[2], sys.argv[3:]))
    if len(sys.argv) > 1 and sys.argv[1] == "--tool":
        sys.exit(tool(sys.argv[2], sys.argv[3:]))
    unittest.main()
