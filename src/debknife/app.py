"""Main urwid application: menu ↔ subscreen navigation and install handoff."""

from __future__ import annotations

import logging
from pathlib import Path
from typing import Any

import urwid

from .commands import build_plan
from .config import Config
from .image import ImageCheckError, ImageInspection
from .installer import Installer, InstallError
from .runner import CommandRunner, RunnerError, SubprocessRunner
from .safety import SafetyError, check_target_disk
from .screens import (
    PALETTE,
    FormScreen,
    InstallLogScreen,
    button_row,
    confirm_wipe_screen,
    disk_screen,
    drop_to_shell,
    image_screen,
    kernel_args_screen,
    localization_screen,
    network_screen,
    parse_ssh_keys,
    summary_screen,
    user_screen,
)

log = logging.getLogger("debknife.app")


class _LogScreenHandler(logging.Handler):
    """Feed debknife log lines into the TUI progress screen."""

    def __init__(self, screen: InstallLogScreen, loop: urwid.MainLoop | None) -> None:
        super().__init__(level=logging.INFO)
        self.screen = screen
        self.loop = loop

    def emit(self, record: logging.LogRecord) -> None:
        self.screen.append(self.format(record))
        if self.loop is not None:
            self.loop.draw_screen()


class App:
    """Archinstall-style main menu and screen router."""

    def __init__(
        self,
        config: Config,
        *,
        runner: CommandRunner | None = None,
        installer: Installer | None = None,
        uefi: bool | None = None,
        image_pinned: bool | None = None,
    ) -> None:
        self.config = config
        self.runner = runner or SubprocessRunner()
        self.installer = installer or Installer(self.runner)
        self.uefi = Path("/sys/firmware/efi").is_dir() if uefi is None else uefi
        self.image_pinned = (config.image is not None) if image_pinned is None else image_pinned
        self.inspection: ImageInspection | None = None
        self.message = ""
        self.error = ""
        self.in_menu = True
        self.main_loop: urwid.MainLoop | None = None
        self.log_screen: InstallLogScreen | None = None
        self.install_handler: logging.Handler | None = None

        self.header = urwid.AttrMap(urwid.Text(""), "header")
        self.body: urwid.Widget = urwid.SolidFill(" ")
        self.footer = urwid.Text("")
        self.frame = urwid.Frame(self.body, header=self.header, footer=self.footer)
        self.open_menu()

    def _set_body(self, widget: urwid.Widget, title: str, *, menu: bool = False) -> None:
        self.body = widget
        self.in_menu = menu
        self.frame.body = widget
        self.header.original_widget.set_text(
            f" debknife :: {title}    [{'UEFI' if self.uefi else 'BIOS'}]"
        )
        self.footer.set_text(" Arrows: move  Enter: select  Esc: back  i: install  q: quit")
        if self.main_loop is not None:
            self.main_loop.widget = self.frame

    def open_menu(self, message: str = "", error: str = "") -> None:
        if message:
            self.message = message
        if error:
            self.error = error
        elif not message:
            self.error = ""
        cfg = self.config
        image_value = (
            f"pinned: {cfg.image}"
            if self.image_pinned and cfg.image
            else (cfg.image or "insert container: ...")
        )
        rows: list[tuple[str, str, Any]] = [
            (
                "Network",
                f"wifi: {cfg.wifi_ssid or 'wired'}",
                lambda _: self.open_section("network"),
            ),
            (
                "Disk",
                f"{cfg.disk or 'select'} ({cfg.effective_install_mode()})",
                lambda _: self.open_section("disk"),
            ),
            (
                "Filesystem",
                cfg.filesystem or "image default",
                lambda _: self.open_section("filesystem"),
            ),
            ("Image", image_value, lambda _: self.open_section("image")),
            (
                "Localization",
                f"{cfg.hostname} / {cfg.timezone}",
                lambda _: self.open_section("localization"),
            ),
            ("User & keys", cfg.username or "root keys", lambda _: self.open_section("user")),
            ("Kernel args", " ".join(cfg.kargs) or "(none)", lambda _: self.open_section("kargs")),
            ("Summary", "review & install", lambda _: self.open_section("summary")),
            ("Recovery shell", "drop to shell", lambda _: drop_to_shell()),
            ("Quit", "exit installer", lambda _: self.quit()),
        ]
        widgets: list[urwid.Widget] = [
            urwid.Text(" Choose a section to configure, then confirm in Summary:"),
            urwid.Divider(),
        ]
        for title, value, callback in rows:
            label = [("menu", f"  {title:<20}"), ("dim", f"[{value}]")]
            widgets.append(urwid.AttrMap(urwid.Button(label, on_press=callback), "menu", "focus"))
        if self.error:
            widgets.append(urwid.Divider())
            widgets.append(urwid.AttrMap(urwid.Text(f" ! {self.error}"), "error"))
        elif self.message:
            widgets.append(urwid.Divider())
            widgets.append(urwid.AttrMap(urwid.Text(f" {self.message}"), "ok"))
        widgets.append(urwid.Divider())
        widgets.append(
            button_row(
                urwid.Button("Install now", on_press=lambda _: self.confirm_install()),
                urwid.Button("Quit", on_press=lambda _: self.quit()),
            )
        )
        self._set_body(urwid.ListBox(urwid.SimpleFocusListWalker(widgets)), "Main Menu", menu=True)

    def _back(self) -> None:
        self.open_menu(self.message)

    def open_section(self, name: str) -> None:
        self.error = ""
        if name == "network":
            self._set_body(
                network_screen(
                    self.config,
                    self.runner,
                    self._save_network,
                    self._back,
                ),
                "Network",
            )
        elif name == "disk":
            self._set_body(
                disk_screen(self.config, self.runner, self._save_disk, self._back),
                "Disk & Encryption",
            )
        elif name == "filesystem":
            self._set_body(
                FormScreen(
                    "Filesystem",
                    [("filesystem", "Filesystem (blank = image default, ext4/xfs/btrfs): ", None)],
                    {"filesystem": self.config.filesystem or ""},
                    self._save_filesystem,
                    self._back,
                    subtitle="ext4 is created with -O verity when selected.",
                ),
                "Filesystem",
            )
        elif name == "image":
            if self.image_pinned:
                self.open_menu("Image is pinned by /etc/debknife/config.toml", error="")
                return
            self._set_body(
                image_screen(self.config, self._save_image, self._back, inspection=self.inspection),
                "Bootc Image",
            )
        elif name == "localization":
            self._set_body(
                localization_screen(self.config, self._save_localization, self._back),
                "Localization",
            )
        elif name == "user":
            self._set_body(user_screen(self.config, self._save_user, self._back), "User & SSH keys")
        elif name == "kargs":
            self._set_body(
                kernel_args_screen(self.config, self._save_kargs, self._back), "Kernel args"
            )
        elif name == "summary":
            self._set_body(
                summary_screen(
                    self.config,
                    self.inspection,
                    self.confirm_install,
                    self._back,
                    warning=self.error,
                ),
                "Summary",
            )
        else:
            raise KeyError(name)

    def _save_network(self, values: dict[str, str]) -> None:
        ssid = values.get("wifi_ssid", "")
        password = values.get("wifi_password", "")
        if ssid and password:
            result = self.runner.run(
                ["nmcli", "dev", "wifi", "connect", ssid, "password", password],
                check=False,
                sensitive=True,
            )
            if result.returncode != 0:
                self.open_menu(error=f"Wi-Fi connect failed: {result.stderr.strip()}")
                return
        self.config.wifi_ssid = ssid or None
        self.open_menu(f"Network configured: {ssid or 'wired'}")

    def _save_disk(self, values: dict[str, str]) -> None:
        cfg = self.config
        cfg.disk = values.get("disk") or None
        cfg.install_mode = values.get("install_mode") or "guided"
        encryption = values.get("encryption") or "none"
        cfg.encryption = None if encryption == "none" else encryption
        cfg.luks_passphrase = values.get("luks_passphrase") or None
        errors = cfg.validate()
        if errors:
            self.open_menu(error="; ".join(errors))
            return
        self.open_menu(f"Disk {cfg.disk} ({cfg.effective_install_mode()})")

    def _save_filesystem(self, values: dict[str, str]) -> None:
        fs = values.get("filesystem") or None
        if fs is not None and fs not in ("ext4", "xfs", "btrfs"):
            self.open_menu(error=f"unsupported filesystem: {fs}")
            return
        self.config.filesystem = fs
        self.open_menu(f"Filesystem: {fs or 'image default'}")

    def _save_image(self, raw: str) -> None:
        try:
            from .image import inspect_image

            inspection = inspect_image(
                self.runner,
                raw,
                pull_secret=self.config.pull_secret,
                probe=True,
                allow_unknown=self.config.allow_unknown_image,
            )
        except (ImageCheckError, RunnerError) as exc:
            self.error = str(exc)
            self._set_body(
                image_screen(
                    self.config,
                    self._save_image,
                    self._back,
                    error=self.error,
                ),
                "Bootc Image",
            )
            return
        self.inspection = inspection
        self.config.image = raw
        self.image_pinned = False
        self.open_menu(f"Image verified: {inspection.ref.canonical} ({inspection.backend})")

    def _save_localization(self, values: dict[str, str]) -> None:
        self.config.hostname = values.get("hostname", "debknife")
        self.config.locale = values.get("locale", "en_US.UTF-8")
        self.config.timezone = values.get("timezone", "UTC")
        self.config.keymap = values.get("keymap", "us")
        errors = self.config.validate()
        if errors:
            self.open_menu(error="; ".join(errors))
            return
        self.open_menu(f"Hostname: {self.config.hostname}")

    def _save_user(self, values: dict[str, str]) -> None:
        cfg = self.config
        cfg.username = values.get("username") or None
        cfg.user_password = values.get("user_password") or None
        cfg.root_ssh_keys = parse_ssh_keys(values.get("root_ssh_keys", ""))
        cfg.pull_secret = values.get("pull_secret") or None
        errors = cfg.validate()
        if errors:
            self.open_menu(error="; ".join(errors))
            return
        self.open_menu("User & SSH keys configured")

    def _save_kargs(self, values: dict[str, str]) -> None:
        self.config.kargs = values.get("kargs", "").split()
        self.open_menu("Kernel arguments updated")

    def verify_image(self) -> None:
        """Validate the configured image before starting the install."""
        if not self.config.image:
            raise ImageCheckError("no image configured — insert container")
        if self.inspection is None or self.inspection.ref.canonical != self.config.image:
            self.inspection = self.installer.check_image(self.config, probe=False)

    def confirm_install(self) -> None:
        missing = self.config.ready()
        errors = self.config.validate()
        issues = check_target_disk(
            self.config.disk or "", self.runner, extra_booted=self.installer._booted
        )
        if missing or errors or issues:
            self.open_menu(error="; ".join([*errors, *[f"missing {m}" for m in missing], *issues]))
            return
        if self.config.acknowledge_destructive:
            self._perform_install()
            return
        self._set_body(
            confirm_wipe_screen(
                self.config.disk or "",
                on_confirm=self._perform_install,
                on_back=self._back,
            ),
            "Confirm disk wipe",
        )

    def _perform_install(self) -> None:
        screen = InstallLogScreen("Installing debknife")
        self.log_screen = screen
        self._set_body(screen, "Installing")
        root_log = logging.getLogger("debknife")
        handler = _LogScreenHandler(screen, self.main_loop)
        self.install_handler = handler
        previous_level = root_log.level
        root_log.setLevel(logging.INFO)
        root_log.addHandler(handler)
        try:
            screen.append("Checking image and preparing install plan...")
            self.inspection = self.installer.check_image(self.config, probe=True)
            plan = build_plan(self.config, self.inspection, uefi=self.uefi)
            log.info("starting install plan (%s): %d steps", plan.mode, len(plan.steps))
            self.installer.execute(plan, self.config)
        except (ImageCheckError, InstallError, RunnerError, SafetyError, ValueError) as exc:
            log.error("install failed: %s", exc)
            self.error = str(exc)
            self.open_menu(error=str(exc))
            return
        finally:
            root_log.removeHandler(handler)
            root_log.setLevel(previous_level)
            self.install_handler = None
        image = self.inspection.ref.canonical if self.inspection else self.config.image
        self.message = f"Install complete for {image}. Remove installation media and reboot."
        screen.append(self.message)
        screen.append("Press Esc to return to the main menu.")

    def quit(self) -> None:
        raise urwid.ExitMainLoop()

    def _unhandled(self, key: str) -> None:
        if key in ("q", "Q"):
            self.quit()
        elif key == "esc" and not self.in_menu:
            self.open_menu(self.message)
        elif key in ("i", "I"):
            self.confirm_install()

    def run(self) -> None:
        if self.image_pinned and self.config.image:
            try:
                self.verify_image()
            except (ImageCheckError, RunnerError) as exc:
                log.warning("configured image check failed: %s", exc)
                self.open_menu(error=str(exc))
        loop = urwid.MainLoop(self.frame, PALETTE, unhandled_input=self._unhandled)
        self.main_loop = loop
        try:
            loop.run()
        finally:
            self.main_loop = None
