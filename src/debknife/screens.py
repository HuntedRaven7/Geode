"""urwid subscreens modeled after butterknife's screen-per-section layout."""

from __future__ import annotations

import logging
import os
from collections.abc import Callable, Sequence
from typing import Any

import urwid

from .config import Config, is_valid_ssh_key
from .disks import list_disks
from .image import ImageInspection

log = logging.getLogger("debknife.screens")

PALETTE = [
    ("header", "white", "dark blue", "bold"),
    ("menu", "light gray", "default"),
    ("focus", "white", "dark cyan", "bold"),
    ("button", "black", "light gray"),
    ("button focus", "white", "dark red", "bold"),
    ("error", "light red", "default", "bold"),
    ("ok", "light green", "default", "bold"),
    ("dim", "dark gray", "default"),
    ("edit", "white", "dark gray"),
    ("edit focus", "white", "dark blue"),
]


def heading(title: str, subtitle: str = "") -> urwid.Widget:
    return urwid.Pile(
        [
            urwid.AttrMap(urwid.Text(f" debknife :: {title}", align="left"), "header"),
            urwid.Text(f" {subtitle}" if subtitle else ""),
            urwid.Divider(),
        ]
    )


def button_row(*buttons: urwid.Button) -> urwid.Widget:
    return urwid.AttrMap(urwid.Columns([("pack", b) for b in buttons], dividechars=2), "button")


class FormScreen(urwid.WidgetWrap):
    """A labeled list of Edit fields with Save/Back buttons."""

    def __init__(
        self,
        title: str,
        fields: Sequence[tuple[str, str, str | None]],
        values: dict[str, str],
        on_save: Callable[[dict[str, str]], None],
        on_back: Callable[[], None],
        *,
        subtitle: str = "",
        error: str = "",
        show_title: bool = True,
    ) -> None:
        self.title = title
        self.on_save = on_save
        self.on_back = on_back
        self.edits: dict[str, urwid.Edit] = {}
        body: list[urwid.Widget] = [heading(title, subtitle)] if show_title else []
        for key, label, mask in fields:
            edit = urwid.Edit(label, values.get(key, ""), mask=mask)
            self.edits[key] = edit
            body.append(urwid.AttrMap(edit, "edit", "edit focus"))
            body.append(urwid.Divider())
        if error:
            body.append(urwid.AttrMap(urwid.Text(f" ! {error}"), "error"))
            body.append(urwid.Divider())
        body.append(
            button_row(
                urwid.Button("Save", on_press=self._save),
                urwid.Button("Back", on_press=lambda _: on_back()),
            )
        )
        self._error_text = urwid.Text("")
        body.append(self._error_text)
        super().__init__(urwid.ListBox(urwid.SimpleFocusListWalker(body)))

    def _save(self, _button: urwid.Button) -> None:
        self.on_save({key: edit.edit_text.strip() for key, edit in self.edits.items()})

    def set_error(self, message: str) -> None:
        self._error_text.set_text(f" ! {message}" if message else "")


def localization_screen(
    config: Config,
    on_save: Callable[[dict[str, str]], None],
    on_back: Callable[[], None],
    error: str = "",
) -> FormScreen:
    return FormScreen(
        "Localization",
        [
            ("hostname", "Hostname: ", None),
            ("locale", "Locale: ", None),
            ("timezone", "Timezone: ", None),
            ("keymap", "Keymap: ", None),
        ],
        {
            "hostname": config.hostname,
            "locale": config.locale,
            "timezone": config.timezone,
            "keymap": config.keymap,
        },
        on_save,
        on_back,
        error=error,
    )


def image_screen(
    config: Config,
    on_save: Callable[[str], None],
    on_back: Callable[[], None],
    *,
    error: str = "",
    inspection: ImageInspection | None = None,
) -> urwid.Widget:
    """Prompt for a container reference when config did not pin one."""
    fields = [("image", "insert container: ", None)]
    screen = FormScreen(
        "Bootc Image",
        fields,
        {"image": config.image or ""},
        lambda vals: on_save(vals["image"]),
        on_back,
        subtitle=(
            "Enter any bootc-compatible OCI image, e.g. ghcr.io/projectbluefin/dakota:stable"
        ),
        error=error,
    )
    if inspection:
        body = screen._w.body  # type: ignore[attr-defined]
        body.insert(
            2,
            urwid.AttrMap(
                urwid.Text(
                    f" OK {inspection.ref.canonical} ({inspection.architecture}, "
                    f"backend: {inspection.backend})"
                ),
                "ok",
            ),
        )
    return screen


def user_screen(
    config: Config,
    on_save: Callable[[dict[str, str]], None],
    on_back: Callable[[], None],
    error: str = "",
) -> FormScreen:
    return FormScreen(
        "User & SSH keys",
        [
            ("username", "Username (optional): ", None),
            ("user_password", "User password (optional): ", "*"),
            ("root_ssh_keys", "Root SSH public key(s), one per line: ", None),
            ("pull_secret", "Registry pull secret path (optional): ", None),
        ],
        {
            "username": config.username or "",
            "user_password": "",
            "root_ssh_keys": "\n".join(config.root_ssh_keys),
            "pull_secret": config.pull_secret or "",
        },
        on_save,
        on_back,
        subtitle="Use SSH keys for access; passphrase LUKS requires manual disk mode.",
        error=error,
    )


def kernel_args_screen(
    config: Config,
    on_save: Callable[[str], None],
    on_back: Callable[[], None],
) -> FormScreen:
    return FormScreen(
        "Kernel arguments",
        [("kargs", "Space-separated kargs: ", None)],
        {"kargs": " ".join(config.kargs)},
        lambda vals: on_save(vals["kargs"]),
        on_back,
        subtitle="Example: console=ttyS0,115200 nosmt",
    )


def disk_screen(
    config: Config,
    runner: Any,
    on_save: Callable[[dict[str, str]], None],
    on_back: Callable[[], None],
    error: str = "",
) -> urwid.Widget:
    form = FormScreen(
        "Disk & Encryption",
        [
            ("disk", "Device (e.g. /dev/sda): ", None),
            ("install_mode", "Mode (guided/manual): ", None),
            ("encryption", "Encryption (none/luks/tpm2-luks): ", None),
            ("luks_passphrase", "LUKS passphrase: ", "*"),
        ],
        {
            "disk": config.disk or "",
            "install_mode": config.install_mode,
            "encryption": config.encryption or "none",
            "luks_passphrase": "",
        },
        on_save,
        on_back,
        error=error,
        show_title=False,
    )
    body: list[urwid.Widget] = [
        heading("Disk & Encryption", "GPT + Discoverable Partitions Specification (DPS)"),
    ]
    disks = list_disks(runner)
    if not disks:
        body.append(urwid.AttrMap(urwid.Text(" ! No disks detected"), "error"))
    else:
        group: list[urwid.RadioButton] = []
        for d in disks:
            size_gib = int(str(d["size"])) / (1024**3)
            label = f"{d['path']}  ({size_gib:.1f} GiB)  {d['model']}".rstrip()
            rb = urwid.RadioButton(
                group,
                label,
                state=(d["path"] == config.disk),
                on_state_change=lambda _btn, state, path=str(d["path"]): (
                    state and form.edits["disk"].set_edit_text(path)
                ),
            )
            body.append(urwid.AttrMap(rb, "menu", "focus"))
    body.append(urwid.Divider())
    body.extend(form._w.body)  # type: ignore[attr-defined]
    screen = urwid.ListBox(urwid.SimpleFocusListWalker(body))
    screen.form = form  # type: ignore[attr-defined]
    return screen


def confirm_wipe_screen(
    disk: str,
    on_confirm: Callable[[], None],
    on_back: Callable[[], None],
) -> FormScreen:
    """Require the exact device path before any destructive disk operation."""

    def save(values: dict[str, str]) -> None:
        if values.get("confirm") != disk:
            screen.set_error(f"Type {disk} exactly to confirm (booted media is always refused)")
            return
        on_confirm()

    screen = FormScreen(
        "Confirm disk wipe",
        [("confirm", f"Type {disk} to confirm: ", None)],
        {},
        save,
        on_back,
        subtitle=f"ALL DATA ON {disk} WILL BE DESTROYED. This cannot be undone.",
    )
    return screen


class InstallLogScreen(urwid.WidgetWrap):
    """Live scrolling command log shown while the installer runs."""

    def __init__(self, title: str = "Installing") -> None:
        self.walker = urwid.SimpleFocusListWalker([urwid.Text(f" {title}...")])
        super().__init__(
            urwid.ListBox(self.walker),
        )

    def append(self, line: str) -> None:
        for part in line.rstrip().splitlines() or [""]:
            self.walker.append(urwid.Text(" " + part))
        self.walker.set_focus(len(self.walker) - 1)

    def lines(self) -> list[str]:
        return [widget.text for widget in self.walker]


def network_screen(
    config: Config,
    runner: Any,
    on_save: Callable[[dict[str, str]], None],
    on_back: Callable[[], None],
    error: str = "",
) -> urwid.Widget:
    result = runner.run(
        ["nmcli", "-t", "-f", "SSID,SIGNAL,SECURITY", "dev", "wifi", "list"], check=False
    )
    networks: list[str] = []
    if result.returncode == 0:
        for line in result.stdout.splitlines():
            parts = line.split(":")
            if parts and parts[0]:
                networks.append(parts[0])
    body: list[urwid.Widget] = [
        heading("Network", "Wi-Fi scan via nmcli; wired connections work automatically")
    ]
    for ssid in dict.fromkeys(networks[:12]):
        body.append(urwid.Text(f"  {ssid}"))
    body.append(urwid.Divider())
    form = FormScreen(
        "Network",
        [("wifi_ssid", "SSID: ", None), ("wifi_password", "Wi-Fi password: ", "*")],
        {"wifi_ssid": config.wifi_ssid or "", "wifi_password": ""},
        on_save,
        on_back,
        error=error,
        show_title=False,
    )
    body.extend(form._w.body)  # type: ignore[attr-defined]
    return urwid.ListBox(urwid.SimpleFocusListWalker(body))


def summary_screen(
    config: Config,
    inspection: ImageInspection | None,
    on_install: Callable[[], None],
    on_back: Callable[[], None],
    *,
    warning: str = "",
) -> urwid.Widget:
    body: list[urwid.Widget] = [
        heading("Installation Summary", "Review selections before writing to disk")
    ]
    redacted = config.redacted_dict()
    order = [
        ("Image", redacted["image"] or "(not set — insert container)"),
        ("Backend", inspection.backend if inspection else "detected at install"),
        ("Digest", inspection.digest[:32] + "..." if inspection and inspection.digest else "-"),
        ("Disk", redacted["disk"] or "-"),
        ("Mode", config.effective_install_mode()),
        ("Filesystem", config.filesystem or "image default"),
        ("Encryption", config.encryption or "none"),
        ("Hostname", redacted["hostname"]),
        ("Locale / TZ / Keymap", f"{config.locale} / {config.timezone} / {config.keymap}"),
        ("User", config.username or "(none)"),
        ("Root SSH keys", str(len(config.root_ssh_keys))),
        ("Kernel args", " ".join(config.kargs) or "(none)"),
    ]
    for label, value in order:
        body.append(urwid.Columns([(24, urwid.Text(f" {label}")), urwid.Text(str(value))]))
    missing = config.ready()
    if missing or warning:
        body.append(urwid.Divider())
        text = " ! " + (warning or "Missing: " + ", ".join(missing))
        body.append(urwid.AttrMap(urwid.Text(text), "error"))
    elif not inspection and config.image:
        body.append(urwid.Divider())
        body.append(urwid.AttrMap(urwid.Text(" Image will be checked before install"), "ok"))
    body.append(urwid.Divider())
    body.append(
        button_row(
            urwid.Button("Confirm & Install", on_press=lambda _: on_install()),
            urwid.Button("Back", on_press=lambda _: on_back()),
            urwid.Button("Shell", on_press=lambda _: drop_to_shell()),
        )
    )
    return urwid.ListBox(urwid.SimpleFocusListWalker(body))


def drop_to_shell() -> None:
    """Suspend the TUI and spawn a root recovery shell (butterknife-style)."""
    import subprocess

    shell = os.environ.get("SHELL", "/bin/bash")
    log.info("dropping to shell: %s", shell)
    try:
        subprocess.run([shell], check=False)
    except OSError as exc:
        log.error("could not start shell: %s", exc)


def parse_ssh_keys(text: str) -> list[str]:
    return [
        line.strip()
        for line in text.splitlines()
        if line.strip() and is_valid_ssh_key(line.strip())
    ]
