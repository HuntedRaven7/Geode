"""End-to-end CLI tests against the fake external toolchain."""

from __future__ import annotations

from pathlib import Path

import pytest

from conftest import HASH, VALID_KEY, apply_fake_env
from debknife import cli

pytestmark = pytest.mark.e2e


def write_config(path: Path, **extra) -> Path:
    lines = [
        'image = "ghcr.io/projectbluefin/dakota:stable"',
        'disk = "/dev/sda"',
        f'root_ssh_keys = ["{VALID_KEY}"]',
        'hostname = "dakota-box"',
        'username = "alice"',
        f'user_password_hash = "{HASH}"',
        f'user_ssh_keys = ["{VALID_KEY}"]',
    ]
    lines.extend(f"{k} = {v!r}" for k, v in extra.items() if isinstance(v, str))
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")
    return path


def test_unattended_guided_install(monkeypatch, tmp_path, fake_bin, tool_calls):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = write_config(tmp_path / "config.toml")
    assert (
        cli.main(["--config", str(cfg), "--unattended", "--log-file", str(tmp_path / "d.log")]) == 0
    )

    calls = tool_calls()
    tools = [c["tool"] for c in calls]
    assert "skopeo" in tools
    assert tools.count("podman") >= 4  # pull, probe, install
    assert any(
        c["tool"] == "podman" and "bootc" in c["argv"] and "to-disk" in c["argv"] for c in calls
    )
    assert any(c["tool"] == "bootc" and c["argv"][:2] == ["install", "mount"] for c in calls)
    assert any(c["tool"] == "bootc" and c["argv"][:2] == ["install", "finalize"] for c in calls)
    assert any(c["tool"] == "umount" for c in calls)

    deploy = fake_bin["capture"] / "deployment"
    assert (deploy / "etc/hostname").read_text() == "dakota-box\n"
    assert (deploy / "etc/locale.conf").read_text() == "LANG=en_US.UTF-8\n"
    assert (deploy / "etc/localtime").is_symlink()
    assert f"alice:{HASH}:" in (deploy / "etc/shadow").read_text()
    assert "alice:x:1000:1000:: /home/alice:/bin/bash" in (deploy / "etc/passwd").read_text()
    assert "sudo:x:27:alice" in (deploy / "etc/group").read_text()
    assert (deploy / "home/alice/.ssh/authorized_keys").read_text() == VALID_KEY + "\n"


def test_unattended_manual_luks_install(monkeypatch, tmp_path, fake_bin, tool_calls):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = write_config(
        tmp_path / "luks.toml",
        install_mode="manual",
        encryption="luks",
        luks_passphrase="correct horse battery staple",
        filesystem="ext4",
    )
    assert cli.main(["--config", str(cfg), "--unattended"]) == 0

    calls = tool_calls()
    argv_all = [" ".join([c["tool"], *c["argv"]]) for c in calls]
    assert any("sfdisk --wipe always /dev/sda" in a for a in argv_all)
    assert any("mkfs.ext4 -O verity -F -L rootfs /dev/mapper/debknife-root" in a for a in argv_all)
    assert any("cryptsetup luksFormat --type luks2" in a for a in argv_all)
    assert any("bootc install to-filesystem" in a for a in argv_all)
    assert any("--root-mount-spec=UUID=" in a for a in argv_all)
    assert any("--karg=rd.luks.uuid=UUID=" in a for a in argv_all)
    assert any("cryptsetup close debknife-root" in a for a in argv_all)
    # Passphrase never appears in any command line or stdin.
    assert all("correct horse battery staple" not in a for a in argv_all)
    assert all("correct horse battery staple" not in (c["stdin"] or "") for c in calls)
    # LUKS key file is staged via file contents, not argv.
    assert any(c["tool"] == "cryptsetup" and "--key-file" in c["argv"] for c in calls)


def test_print_plan_and_dry_run(monkeypatch, tmp_path, fake_bin, tool_calls, capsys):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = write_config(tmp_path / "config.toml")
    assert cli.main(["--config", str(cfg), "--print-plan"]) == 0
    out = capsys.readouterr().out
    assert "podman pull" in out
    assert "bootc install to-disk" in out
    assert tool_calls()  # only skopeo inspect for image check

    fake_bin["log"].write_text("", encoding="utf-8")
    assert cli.main(["--config", str(cfg), "--dry-run"]) == 0
    assert tool_calls() == []


def test_incomplete_unattended_config_returns_2(monkeypatch, tmp_path, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = tmp_path / "empty.toml"
    cfg.write_text("# image intentionally unset\n", encoding="utf-8")
    assert cli.main(["--config", str(cfg), "--unattended"]) == 2


def test_arch_mismatch_fails_early(monkeypatch, tmp_path, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv("FAKE_SKOPEO_ARCH", "arm64")
    cfg = write_config(tmp_path / "config.toml")
    assert cli.main(["--config", str(cfg), "--unattended"]) == 1
