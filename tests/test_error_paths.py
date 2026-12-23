"""Unit/e2e tests for error handling and keybindings."""

from __future__ import annotations

import pytest
import urwid

from conftest import VALID_KEY
from debknife import cli
from debknife.app import App
from debknife.config import Config
from debknife.image import ImageCheckError
from debknife.installer import Installer
from debknife.runner import DryRunRunner, SubprocessRunner
from debknife.screens import parse_ssh_keys


def test_installer_check_image_requires_image():
    with pytest.raises(ImageCheckError, match="no image"):
        Installer(DryRunRunner()).check_image(Config())


def test_parse_ssh_keys_filters_invalid():
    assert parse_ssh_keys(f"{VALID_KEY}\ngarbage\n\n") == [VALID_KEY]


def test_tui_invalid_image_shows_error(monkeypatch, fake_bin):
    from conftest import apply_fake_env

    apply_fake_env(monkeypatch, fake_bin)
    app = App(Config(), runner=SubprocessRunner(), uefi=True, image_pinned=False)
    app._save_image("ghcr.io/org/image;rm -rf /")
    assert "invalid characters" in app.error
    assert "insert container: " in app.body.edits["image"].caption


def test_tui_invalid_disk_shows_error(monkeypatch, fake_bin):
    from conftest import apply_fake_env

    apply_fake_env(monkeypatch, fake_bin)
    app = App(Config(), runner=SubprocessRunner(), uefi=True, image_pinned=False)
    app._save_disk(
        {"disk": "/dev/sda", "install_mode": "guided", "encryption": "luks", "luks_passphrase": ""}
    )
    assert "luks_passphrase" in app.error


def test_tui_wifi_failure_shows_error(monkeypatch, fake_bin):
    from conftest import apply_fake_env

    apply_fake_env(monkeypatch, fake_bin)
    monkeypatch.setenv("FAKE_FAIL_NMCLI", "1")
    app = App(Config(), runner=SubprocessRunner(), uefi=True, image_pinned=False)
    app._save_network({"wifi_ssid": "MyWifi", "wifi_password": "secret"})
    assert "Wi-Fi connect failed" in app.error


def test_tui_unhandled_keys(monkeypatch, fake_bin):
    from conftest import apply_fake_env

    apply_fake_env(monkeypatch, fake_bin)
    app = App(Config(image="ghcr.io/org/os:latest"), runner=SubprocessRunner(), image_pinned=True)
    app.open_section("localization")
    assert not app.in_menu
    app._unhandled("esc")
    assert app.in_menu
    with pytest.raises(urwid.ExitMainLoop):
        app._unhandled("q")
    # 'i' with missing config returns to menu with error rather than crashing
    app._unhandled("i")
    assert app.error


def test_cli_root_check(monkeypatch, tmp_path):
    monkeypatch.setattr("os.geteuid", lambda: 1000)
    cfg = tmp_path / "c.toml"
    cfg.write_text('image = "ghcr.io/org/os:latest"\ndisk = "/dev/sda"\n', encoding="utf-8")
    assert cli.main(["--config", str(cfg), "--unattended"]) == 1


def test_cli_wait_for_network(monkeypatch, fake_bin):
    from conftest import apply_fake_env

    apply_fake_env(monkeypatch, fake_bin)
    runner = SubprocessRunner()
    assert cli.wait_for_network(runner, attempts=2)
    monkeypatch.setenv("FAKE_FAIL_NMCLI", "1")
    assert not cli.wait_for_network(runner, attempts=2)
