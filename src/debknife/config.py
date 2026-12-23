"""Configuration model and TOML loader for debknife."""

from __future__ import annotations

import json
import re
import tomllib
from collections.abc import Mapping, Sequence
from dataclasses import asdict, dataclass, field, fields
from pathlib import Path
from typing import Any

DEFAULT_CONFIG_PATHS = ("/etc/debknife/config.toml", "/live/debknife/config.toml")

USERNAME_RE = re.compile(r"^[a-z_][a-z0-9_-]*\$?$")
HOSTNAME_RE = re.compile(r"^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")
LOCALE_RE = re.compile(r"^[a-zA-Z0-9_.@-]+$")
KEYMAP_RE = re.compile(r"^[a-zA-Z0-9_-]+$")
TIMEZONE_RE = re.compile(r"^[a-zA-Z0-9_+/-]+$")
SSH_KEY_PREFIXES = ("ssh-ed25519 ", "ssh-rsa ", "ecdsa-sha2-", "sk-ssh-ed25519@", "sk-ecdsa-sha2-")

FILESYSTEMS = ("ext4", "xfs", "btrfs")
BOOTLOADERS = ("grub", "systemd", "ukiboot", "none")
INSTALL_MODES = ("guided", "manual")


class ConfigError(ValueError):
    """Invalid or unreadable debknife configuration."""


@dataclass
class Config:
    """All user selections, either from TOML config, TUI, or unattended CLI."""

    image: str | None = None
    auto_install: bool = False
    reboot: bool = False
    acknowledge_destructive: bool = False
    offline: bool = False
    copy_network_profiles: bool = True

    install_mode: str = "guided"
    disk: str | None = None
    filesystem: str | None = None  # None = follow the image's bootc install config
    encryption: str | None = None  # None | "luks" | "tpm2-luks"
    luks_passphrase: str | None = None
    bootloader: str | None = None  # None = let bootc choose

    hostname: str = "debknife"
    locale: str = "en_US.UTF-8"
    timezone: str = "UTC"
    keymap: str = "us"

    username: str | None = None
    user_password: str | None = None
    user_password_hash: str | None = None
    user_ssh_keys: list[str] = field(default_factory=list)
    user_groups: list[str] = field(default_factory=lambda: ["sudo", "wheel"])
    root_ssh_keys: list[str] = field(default_factory=list)

    pull_secret: str | None = None
    wifi_ssid: str | None = None
    wifi_password: str | None = None
    kargs: list[str] = field(default_factory=list)
    target_imgref: str | None = None
    allow_unknown_image: bool = False
    extra_etc_files: dict[str, str] = field(default_factory=dict)

    def ready(self) -> list[str]:
        """Return a list of missing requirements (empty means ready to install)."""
        missing: list[str] = []
        if not self.image or not self.image.strip():
            missing.append("image (container reference)")
        if not self.disk or not self.disk.strip():
            missing.append("target disk")
        has_root_key = bool(self.root_ssh_keys)
        has_user_key = bool(self.username and self.user_ssh_keys)
        has_user_password = bool(self.username and (self.user_password or self.user_password_hash))
        if not (has_root_key or has_user_key or has_user_password):
            missing.append("at least one SSH public key or user password")
        return missing

    def validate(self) -> list[str]:
        """Validate all fields; return errors (empty means valid)."""
        errors: list[str] = []
        if self.install_mode not in INSTALL_MODES:
            errors.append(f"install_mode must be one of {', '.join(INSTALL_MODES)}")
        if self.filesystem is not None and self.filesystem not in FILESYSTEMS:
            errors.append(f"filesystem must be one of {', '.join(FILESYSTEMS)}")
        if self.bootloader is not None and self.bootloader not in BOOTLOADERS:
            errors.append(f"bootloader must be one of {', '.join(BOOTLOADERS)}")
        if self.encryption not in (None, "luks", "tpm2-luks"):
            errors.append("encryption must be 'luks', 'tpm2-luks', or unset")
        if self.encryption == "luks" and not self.luks_passphrase:
            errors.append("luks_passphrase is required for encryption='luks'")
        if self.encryption == "luks" and self.install_mode == "guided":
            errors.append("passphrase LUKS requires install_mode='manual'")
        if not HOSTNAME_RE.fullmatch(self.hostname):
            errors.append("hostname contains invalid characters")
        if not LOCALE_RE.fullmatch(self.locale):
            errors.append("locale contains invalid characters")
        if not KEYMAP_RE.fullmatch(self.keymap):
            errors.append("keymap contains invalid characters")
        if not TIMEZONE_RE.fullmatch(self.timezone) or ".." in self.timezone:
            errors.append("timezone contains invalid characters")
        if self.username is not None and not USERNAME_RE.fullmatch(self.username):
            errors.append("username contains invalid characters")
        for key in [*self.root_ssh_keys, *self.user_ssh_keys]:
            if not is_valid_ssh_key(key):
                errors.append("invalid SSH public key")
                break
        for karg in self.kargs:
            if not karg or any(c.isspace() or c == "\x00" for c in karg):
                errors.append(f"invalid kernel argument: {karg!r}")
                break
        for path in self.extra_etc_files:
            if not is_safe_etc_path(path):
                errors.append(f"unsafe extra_etc_files path: {path!r}")
                break
        return errors

    def effective_install_mode(self) -> str:
        if self.encryption == "luks":
            return "manual"
        return self.install_mode

    def redacted_dict(self) -> dict[str, Any]:
        data = asdict(self)
        for secret in ("luks_passphrase", "user_password", "user_password_hash", "wifi_password"):
            if data.get(secret):
                data[secret] = "***"
        return data

    def to_toml(self) -> str:
        """Serialize to TOML (used to persist TUI selections and examples)."""
        lines: list[str] = []
        for f in fields(self):
            value = getattr(self, f.name)
            if value is None or value == "" or value == [] or value == {}:
                continue
            if isinstance(value, (dict, list, str, bool, int, float)):
                lines.append(f"{f.name} = {json.dumps(value, ensure_ascii=False)}")
        return "\n".join(lines) + "\n"


def is_valid_ssh_key(key: str) -> bool:
    """Check that a string looks like a single-line SSH public key."""
    if not key or "\n" in key or "\r" in key or "\x00" in key:
        return False
    if not any(key.startswith(prefix) for prefix in SSH_KEY_PREFIXES):
        return False
    parts = key.split()
    return len(parts) >= 2 and len(parts[1]) >= 20


def is_safe_etc_path(path: str) -> bool:
    """Reject absolute paths, parent traversal, and NUL/control characters."""
    if not path or path.startswith("/") or "\x00" in path or any(c in path for c in "\n\r"):
        return False
    parts = Path(path).parts
    return bool(parts) and ".." not in parts and not any(p == "." for p in parts)


CONFIG_KEYS = {f.name for f in fields(Config)}


def parse_config_dict(data: dict[str, Any]) -> Config:
    """Build a Config from a parsed TOML mapping, rejecting unknown keys and bad types."""
    unknown = set(data) - CONFIG_KEYS
    if unknown:
        raise ConfigError(f"unknown config keys: {', '.join(sorted(unknown))}")
    typed: dict[str, Any] = {}
    list_fields = {"kargs", "root_ssh_keys", "user_ssh_keys", "user_groups"}
    bool_fields = {
        "auto_install",
        "reboot",
        "allow_unknown_image",
        "acknowledge_destructive",
        "offline",
        "copy_network_profiles",
    }
    str_fields = CONFIG_KEYS - list_fields - bool_fields - {"extra_etc_files"}
    for key, value in data.items():
        if key in str_fields and not isinstance(value, str):
            raise ConfigError(f"{key} must be a string")
        elif key in bool_fields and not isinstance(value, bool):
            raise ConfigError(f"{key} must be a boolean")
        elif key in list_fields:
            if not isinstance(value, list) or not all(isinstance(v, str) for v in value):
                raise ConfigError(f"{key} must be a list of strings")
        elif key == "extra_etc_files" and (
            not isinstance(value, dict)
            or not all(isinstance(k, str) and isinstance(v, str) for k, v in value.items())
        ):
            raise ConfigError("extra_etc_files must be a mapping of strings")
        typed[key] = value
    cfg = Config(**typed)
    errors = cfg.validate()
    if errors:
        raise ConfigError("; ".join(errors))
    return cfg


def merge_mappings(*maps: Mapping[str, Any]) -> dict[str, Any]:
    """Shallow-merge config mappings; later mappings win."""
    merged: dict[str, Any] = {}
    for m in maps:
        merged.update(m)
    return merged


def load_config(
    paths: Sequence[str | Path] = DEFAULT_CONFIG_PATHS,
    *,
    overrides: Mapping[str, Any] | None = None,
) -> Config:
    """Load TOML config files in order (later override earlier), then apply overrides."""
    maps: list[dict[str, Any]] = []
    for path in paths:
        p = Path(path)
        if not p.exists():
            continue
        try:
            with p.open("rb") as fh:
                maps.append(tomllib.load(fh))
        except (OSError, tomllib.TOMLDecodeError) as exc:
            raise ConfigError(f"cannot read {p}: {exc}") from exc
    if overrides:
        maps.append(dict(overrides))
    return parse_config_dict(merge_mappings(*maps))
