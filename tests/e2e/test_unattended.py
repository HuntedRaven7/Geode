"""End-to-end CLI tests against the fake external toolchain."""

from __future__ import annotations

import pytest

from conftest import HASH, VALID_KEY, apply_fake_env, write_config
from debknife import cli

pytestmark = pytest.mark.e2e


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


def test_offline_oci_install_and_wifi_profiles(monkeypatch, tmp_path, fake_bin, tool_calls):
    apply_fake_env(monkeypatch, fake_bin)
    nm_dir = tmp_path / "nm"
    nm_dir.mkdir()
    (nm_dir / "MyWifi.nmconnection").write_text("[connection]\nid=MyWifi\n", encoding="utf-8")
    monkeypatch.setenv("DEBKNIFE_NM_CONNECTIONS", str(nm_dir))
    cfg = tmp_path / "offline.toml"
    cfg.write_text(
        'image = "oci:/opt/debknife/image:latest"\n'
        'target_imgref = "ghcr.io/projectbluefin/dakota:stable"\n'
        'disk = "/dev/sda"\n'
        "acknowledge_destructive = true\n"
        "offline = true\n"
        f'root_ssh_keys = ["{VALID_KEY}"]\n',
        encoding="utf-8",
    )
    assert cli.main(["--config", str(cfg), "--unattended"]) == 0
    calls = tool_calls()
    assert any(
        c["tool"] == "skopeo"
        and c["argv"][:1] == ["copy"]
        and "containers-storage:localhost/debknife/offline:latest" in c["argv"]
        for c in calls
    )
    assert not any(c["tool"] == "podman" and c["argv"][:1] == ["pull"] for c in calls)
    bootc = next(" ".join(c["argv"]) for c in calls if "to-disk" in c["argv"])
    assert "localhost/debknife/offline:latest" in bootc
    assert "--target-imgref=ghcr.io/projectbluefin/dakota:stable" in bootc
    deploy = fake_bin["capture"] / "deployment"
    assert (deploy / "etc/NetworkManager/system-connections/MyWifi.nmconnection").read_text() == (
        "[connection]\nid=MyWifi\n"
    )


def test_arch_style_composefs_uki_install(monkeypatch, tmp_path, fake_bin, tool_calls):
    """An Arch-style sealed UKI/composefs image uses wheel-only admin group."""
    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv("FAKE_IMAGE_MARKERS", "/usr/bin/bootc\n/usr/lib/bootc/6.12-uki.efi")
    cfg = tmp_path / "arch.toml"
    cfg.write_text(
        'image = "ghcr.io/example/arch-bootc:latest"\n'
        'disk = "/dev/sda"\n'
        "acknowledge_destructive = true\n"
        'username = "alice"\n'
        'user_groups = ["wheel"]\n'
        f'root_ssh_keys = ["{VALID_KEY}"]\n'
        f'user_ssh_keys = ["{VALID_KEY}"]\n',
        encoding="utf-8",
    )
    assert cli.main(["--config", str(cfg), "--unattended"]) == 0
    calls = tool_calls()
    assert any(c["tool"] == "podman" and "to-disk" in c["argv"] for c in calls)
    deploy = fake_bin["capture"] / "deployment"
    group = (deploy / "etc/group").read_text()
    assert "wheel:x:10:alice" in group
    assert "sudo:x:27:alice" not in group
    assert (deploy / "home/alice/.ssh/authorized_keys").read_text() == VALID_KEY + "\n"


def test_offline_cached_image_check(monkeypatch, tmp_path, fake_bin, tool_calls):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = write_config(tmp_path / "cached.toml", offline=True)
    assert cli.main(["--config", str(cfg), "--unattended"]) == 0
    calls = tool_calls()
    assert any(c["tool"] == "podman" and c["argv"][:2] == ["image", "inspect"] for c in calls)
    assert not any(c["tool"] == "skopeo" for c in calls)
    assert not any(c["tool"] == "podman" and c["argv"][:1] == ["pull"] for c in calls)


def test_arch_mismatch_fails_early(monkeypatch, tmp_path, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv("FAKE_SKOPEO_ARCH", "arm64")
    cfg = write_config(tmp_path / "config.toml")
    assert cli.main(["--config", str(cfg), "--unattended"]) == 1
