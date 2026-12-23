"""Fault-injection e2e tests: external command failures surface clean errors."""

from __future__ import annotations

import pytest

from conftest import apply_fake_env, write_config
from debknife import cli

pytestmark = pytest.mark.e2e

FAIL_VARS = [
    "FAKE_FAIL_SKOPEO",
    "FAKE_FAIL_PODMAN",
    "FAKE_FAIL_SFDISK",
    "FAKE_FAIL_MKFS_FAT",
    "FAKE_FAIL_MKFS_EXT4",
    "FAKE_FAIL_CRYPTSETUP",
    "FAKE_FAIL_BLKID",
    "FAKE_FAIL_MOUNT",
    "FAKE_FAIL_BOOTC",
]


@pytest.mark.parametrize("fail_var", FAIL_VARS)
def test_command_failure_returns_error(monkeypatch, tmp_path, fake_bin, fail_var):
    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv(fail_var, "1")
    cfg = write_config(
        tmp_path / "fault.toml",
        install_mode="manual",
        encryption="luks",
        luks_passphrase="correct horse battery staple",
    )
    assert cli.main(["--config", str(cfg), "--unattended"]) == 1


def test_guided_lsblk_failure_returns_error(monkeypatch, tmp_path, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv("FAKE_FAIL_LSBLK", "1")
    cfg = write_config(tmp_path / "fault.toml")
    assert cli.main(["--config", str(cfg), "--unattended"]) == 1


def test_unattended_requires_explicit_acknowledgement(monkeypatch, tmp_path, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = tmp_path / "no-ack.toml"
    cfg.write_text(
        'image = "ghcr.io/projectbluefin/dakota:stable"\n'
        'disk = "/dev/sda"\n'
        'root_ssh_keys = ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI' + "A" * 40 + ' test@example"]\n',
        encoding="utf-8",
    )
    assert cli.main(["--config", str(cfg), "--unattended"]) == 2
    assert cli.main(["--config", str(cfg), "--unattended", "--acknowledge-destructive"]) == 0


def test_booted_disk_never_wiped_even_with_acknowledgement(monkeypatch, tmp_path, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv("DEBKNIFE_CMDLINE", "root=/dev/sda2")
    cfg = write_config(tmp_path / "booted.toml")
    assert cli.main(["--config", str(cfg), "--unattended"]) == 1
