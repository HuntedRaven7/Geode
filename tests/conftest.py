"""Shared fixtures for unit, property-based, and e2e tests."""

from __future__ import annotations

import json
import os
import shutil
import subprocess
from collections.abc import Callable
from pathlib import Path
from typing import Any

import pytest

from debknife.config import Config

VALID_KEY = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + "A" * 40 + " test@example"
HASH = "$6$" + "a" * 16 + "$" + "b" * 86


def apply_fake_env(monkeypatch, fake_bin: dict[str, Any]) -> None:
    """Point PATH and fake toolchain env vars at the test shims."""
    for key, value in fake_bin["env"].items():
        if key == "PATH" or key.startswith("FAKE_") or key.startswith("DEBKNIFE_"):
            monkeypatch.setenv(key, value)
    # CLI enforces root; e2e tests run unprivileged against fake tool shims.
    monkeypatch.setattr("os.geteuid", lambda: 0)


TOOLS = (
    "skopeo",
    "podman",
    "sfdisk",
    "mkfs.fat",
    "mkfs.ext4",
    "mkfs.xfs",
    "mkfs.btrfs",
    "cryptsetup",
    "blkid",
    "mount",
    "umount",
    "mkdir",
    "udevadm",
    "bootc",
    "lsblk",
    "nmcli",
    "openssl",
    "systemctl",
)


@pytest.fixture
def valid_config() -> Config:
    return Config(
        image="ghcr.io/projectbluefin/dakota:stable",
        disk="/dev/sda",
        root_ssh_keys=[VALID_KEY],
        hostname="debknife-test",
    )


@pytest.fixture
def fake_bin(tmp_path: Path) -> dict[str, Any]:
    """Install fake external tool shims on PATH and capture their invocations."""
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log = tmp_path / "tools.jsonl"
    capture = tmp_path / "capture"
    capture.mkdir()
    source = Path(__file__).parent / "e2e" / "fake_toolchain.py"
    for tool in TOOLS:
        target = bin_dir / tool
        shutil.copyfile(source, target)
        target.chmod(0o755)
    env = os.environ.copy()
    env["PATH"] = f"{bin_dir}:{env['PATH']}"
    env["FAKE_TOOLCHAIN_LOG"] = str(log)
    env["FAKE_CAPTURE_DIR"] = str(capture)
    env["DEBKNIFE_SKIP_NETWORK_WAIT"] = "1"
    return {"bin": bin_dir, "log": log, "capture": capture, "env": env}


@pytest.fixture
def tool_calls(fake_bin: dict[str, Any]) -> Callable[[], list[dict[str, Any]]]:
    def load() -> list[dict[str, Any]]:
        if not fake_bin["log"].exists():
            return []
        return [json.loads(line) for line in fake_bin["log"].read_text().splitlines() if line]

    return load


class ScriptedRunner:
    """Unit-test runner matching argv prefixes to canned responses."""

    def __init__(
        self, responses: dict[tuple[str, ...], tuple[int, str, str]] | None = None
    ) -> None:
        self.responses = responses or {}
        self.history: list[tuple[str, ...]] = []

    def run(
        self,
        argv: Any,
        *,
        stdin: str | None = None,
        check: bool = True,
        env: Any = None,
        sensitive: bool = False,
    ) -> subprocess.CompletedProcess[str]:
        argv = tuple(str(a) for a in argv)
        self.history.append(argv)
        for prefix, (code, out, err) in self.responses.items():
            if argv[: len(prefix)] == prefix:
                result = subprocess.CompletedProcess(argv, code, out, err)
                if check and code != 0:
                    from debknife.runner import RunnerError

                    raise RunnerError(argv, code, err)
                return result
        return subprocess.CompletedProcess(argv, 0, "", "")


@pytest.fixture
def scripted_runner() -> Callable[..., ScriptedRunner]:
    return ScriptedRunner


@pytest.fixture
def inspect_response() -> dict[str, Any]:
    return {
        "Architecture": "amd64",
        "Os": "linux",
        "Digest": "sha256:" + "b" * 64,
        "Created": "2026-01-01T00:00:00Z",
        "Labels": {},
    }
