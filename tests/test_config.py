from __future__ import annotations

import pytest

from conftest import VALID_KEY
from debknife.config import (
    Config,
    ConfigError,
    is_safe_etc_path,
    is_valid_ssh_key,
    load_config,
    merge_mappings,
    parse_config_dict,
)


def test_load_config_layers_and_overrides(tmp_path):
    etc = tmp_path / "etc.toml"
    live = tmp_path / "live.toml"
    etc.write_text(
        f'image = "ghcr.io/projectbluefin/dakota:stable"\n'
        f'hostname = "from-etc"\n'
        f'root_ssh_keys = ["{VALID_KEY}"]\n',
        encoding="utf-8",
    )
    live.write_text('hostname = "from-live"\ndisk = "/dev/nvme0n1"\n', encoding="utf-8")
    cfg = load_config([etc, live], overrides={"hostname": "from-cli"})
    assert cfg.image == "ghcr.io/projectbluefin/dakota:stable"
    assert cfg.hostname == "from-cli"
    assert cfg.disk == "/dev/nvme0n1"
    assert cfg.root_ssh_keys == [VALID_KEY]
    assert cfg.ready() == []


def test_missing_config_paths_are_ignored(tmp_path):
    cfg = load_config([tmp_path / "nope.toml"])
    assert cfg == Config()


def test_invalid_toml_raises(tmp_path):
    bad = tmp_path / "bad.toml"
    bad.write_text("image = [unclosed", encoding="utf-8")
    with pytest.raises(ConfigError, match="cannot read"):
        load_config([bad])


def test_unknown_key_rejected():
    with pytest.raises(ConfigError, match="unknown config keys: banana"):
        parse_config_dict({"banana": 1})


def test_type_validation():
    with pytest.raises(ConfigError, match="must be a string"):
        parse_config_dict({"hostname": 5})
    with pytest.raises(ConfigError, match="must be a list of strings"):
        parse_config_dict({"root_ssh_keys": [1, 2]})
    with pytest.raises(ConfigError, match="must be a mapping of strings"):
        parse_config_dict({"extra_etc_files": {"a": 1}})


def test_ready_requires_image_disk_and_credentials():
    cfg = Config()
    assert set(cfg.ready()) == {
        "image (container reference)",
        "target disk",
        "at least one SSH public key or user password",
    }
    cfg.image = "ghcr.io/projectbluefin/dakota:stable"
    cfg.disk = "/dev/sda"
    cfg.username = "alice"
    cfg.user_password = "secret"
    assert cfg.ready() == []


@pytest.mark.parametrize(
    "field,value",
    [
        ("hostname", "bad host"),
        ("hostname", "a" * 64),
        ("locale", "en;rm -rf"),
        ("timezone", "../../etc"),
        ("keymap", "us\n"),
        ("username", "0bad"),
        ("filesystem", "ntfs"),
        ("bootloader", "lilo"),
        ("install_mode", "magic"),
        ("encryption", "luks"),
        ("extra_etc_files", {"../escape": "x"}),
        ("kargs", ["console=ttyS0\nreboot"]),
        ("root_ssh_keys", ["not a key"]),
    ],
)
def test_validate_rejects_unsafe_values(field, value):
    cfg = Config(**{field: value})
    assert cfg.validate(), f"expected validation error for {field}={value!r}"


def test_luks_requires_manual_mode():
    cfg = Config(encryption="luks", luks_passphrase="hunter2", install_mode="guided")
    assert "passphrase LUKS requires install_mode='manual'" in cfg.validate()
    assert cfg.effective_install_mode() == "manual"


def test_redacted_dict_and_toml_roundtrip(valid_config):
    valid_config.luks_passphrase = "topsecret"
    valid_config.user_password = "hunter2"
    redacted = valid_config.redacted_dict()
    assert redacted["luks_passphrase"] == "***"
    assert redacted["user_password"] == "***"
    assert "topsecret" not in str(redacted)
    parsed = parse_config_dict(__import__("tomllib").loads(valid_config.to_toml()))
    assert parsed.image == valid_config.image
    assert parsed.hostname == valid_config.hostname
    assert parsed.root_ssh_keys == valid_config.root_ssh_keys


def test_merge_mappings():
    assert merge_mappings({"a": 1, "b": 2}, {"b": 3}) == {"a": 1, "b": 3}


def test_ssh_key_validation():
    assert is_valid_ssh_key(VALID_KEY)
    assert not is_valid_ssh_key("ssh-ed25519 short\n")
    assert not is_valid_ssh_key("echo hi")


def test_safe_etc_path():
    assert is_safe_etc_path("hosts")
    assert is_safe_etc_path("ssh/sshd_config.d/10.conf")
    for bad in ("", "/etc/passwd", "../passwd", "a/../../b", "a\x00b", "a\nb"):
        assert not is_safe_etc_path(bad)
