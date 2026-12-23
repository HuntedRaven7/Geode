"""End-to-end urwid TUI tests: image prompt, screen navigation, install handoff."""

from __future__ import annotations

import pytest
import urwid

from conftest import HASH, VALID_KEY, apply_fake_env
from debknife.app import App
from debknife.config import Config
from debknife.runner import SubprocessRunner

pytestmark = pytest.mark.e2e


def render(widget):
    return widget.render((80, 24), focus=True).text


def render_ascii(widget) -> str:
    return "\n".join(bytes(line).decode("utf-8", errors="replace") for line in render(widget))


def test_unpinned_image_prompt_and_full_tui_flow(monkeypatch, fake_bin, tool_calls):
    apply_fake_env(monkeypatch, fake_bin)
    app = App(Config(), runner=SubprocessRunner(), uefi=True, image_pinned=False)
    assert "insert container: ..." in render_ascii(app.body)

    # Image screen shows the exact prompt label requested by the user.
    app.open_section("image")
    image_form = app.body
    assert "insert container: " in image_form.edits["image"].caption
    image_form.edits["image"].set_edit_text("ghcr.io/projectbluefin/dakota:stable")
    app._save_image("ghcr.io/projectbluefin/dakota:stable")
    assert app.config.image == "ghcr.io/projectbluefin/dakota:stable"
    assert app.inspection is not None
    assert app.inspection.backend == "composefs"
    assert "Image verified" in app.message

    app._save_disk(
        {
            "disk": "/dev/sda",
            "install_mode": "guided",
            "encryption": "none",
            "luks_passphrase": "",
        }
    )
    app._save_localization(
        {"hostname": "tui-box", "locale": "en_US.UTF-8", "timezone": "UTC", "keymap": "us"}
    )
    app._save_user(
        {
            "username": "bob",
            "user_password": "",
            "root_ssh_keys": VALID_KEY,
            "pull_secret": "",
        }
    )
    app._save_kargs({"kargs": "console=ttyS0,115200"})
    app._save_filesystem({"filesystem": ""})
    app._save_network({"wifi_ssid": "MyWifi", "wifi_password": "secret123"})

    calls = tool_calls()
    assert any(c["tool"] == "nmcli" and c["argv"][:3] == ["dev", "wifi", "connect"] for c in calls)
    # The Wi-Fi secret is only passed to nmcli connect; no other command sees it.
    secret_calls = [c for c in calls if "secret123" in " ".join(c["argv"])]
    assert len(secret_calls) == 1 and secret_calls[0]["tool"] == "nmcli"

    app.open_section("summary")
    summary = render_ascii(app.body)
    assert "tui-box" in summary
    assert "composefs" in summary
    assert "Confirm & Install" in summary

    app.confirm_install()
    # Destructive wipe requires typing the exact disk name.
    assert "Type /dev/sda to confirm" in app.body.edits["confirm"].caption
    app.body.set_error("")
    app.body.on_save({"confirm": "/dev/sdb"})
    assert "Type /dev/sda exactly" in app.body._error_text.text
    app.body.on_save({"confirm": "/dev/sda"})
    assert any("starting install plan" in line for line in app.log_screen.lines())
    calls = tool_calls()
    assert any(c["tool"] == "podman" and "to-disk" in c["argv"] for c in calls)
    deploy = fake_bin["capture"] / "deployment"
    assert (deploy / "etc/hostname").read_text() == "tui-box\n"
    assert "bob:x:1000:1000:: /home/bob:/bin/bash" in (deploy / "etc/passwd").read_text()


def test_pinned_image_skips_prompt(monkeypatch, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    app = App(
        Config(
            image="ghcr.io/projectbluefin/dakota:stable", disk="/dev/sda", root_ssh_keys=[VALID_KEY]
        ),
        runner=SubprocessRunner(),
        uefi=True,
        image_pinned=True,
    )
    assert "pinned:" in render_ascii(app.body)
    assert "insert container:" not in render_ascii(app.body)
    app.open_section("image")
    assert app.in_menu is True
    assert "pinned by" in app.message


def test_disk_radio_buttons_populate_device_field(monkeypatch, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    app = App(Config(), runner=SubprocessRunner(), uefi=True, image_pinned=False)
    app.open_section("disk")
    screen = app.body
    radios = [
        w.original_widget
        for w in screen.body
        if hasattr(w, "original_widget") and hasattr(w.original_widget, "group")
    ]
    assert len(radios) == 1
    radios[0].set_state(True)
    assert screen.form.edits["disk"].edit_text == "/dev/sda"


def test_render_every_screen(monkeypatch, fake_bin):
    apply_fake_env(monkeypatch, fake_bin)
    cfg = Config(
        image="ghcr.io/projectbluefin/dakota:stable",
        disk="/dev/sda",
        root_ssh_keys=[VALID_KEY],
        username="alice",
        user_password_hash=HASH,
    )
    app = App(cfg, runner=SubprocessRunner(), uefi=True, image_pinned=True)
    for name in (
        "network",
        "disk",
        "filesystem",
        "image",
        "localization",
        "user",
        "kargs",
        "summary",
    ):
        app.open_section(name)
        canvas = app.body.render((80, 24), focus=True)
        assert canvas.rows() > 0
    with pytest.raises(urwid.ExitMainLoop):
        app.quit()
