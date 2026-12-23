from __future__ import annotations

import json
from pathlib import Path

from conftest import VALID_KEY
from debknife.commands import build_plan
from debknife.config import Config
from debknife.installer import (
    Installer,
    apply_machine_files,
    build_machine_files,
    copy_network_profiles,
    merge_group_content,
    merge_passwd_line,
    merge_shadow_line,
    next_free_uid,
)
from debknife.runner import DryRunRunner


def test_next_free_uid():
    assert (
        next_free_uid("root:x:0:0::/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/bash\n")
        == 1001
    )


def test_merge_account_lines_idempotent():
    content = "root:x:0:0::/root:/bin/bash\n"
    out = merge_passwd_line(content, "alice", 1000, "/home/alice")
    assert merge_passwd_line(out, "alice", 1000, "/home/alice") == out
    shadow = merge_shadow_line("", "alice", "$6$salt$hash")
    assert shadow.startswith("alice:$6$salt$hash:")


def test_merge_group_content():
    seed = "root:x:0:\nsudo:x:27:\n"
    out = merge_group_content(seed, "alice", ["sudo", "wheel"])
    assert "sudo:x:27:alice" in out
    assert "wheel:x:28:alice" in out
    assert merge_group_content(out, "alice", ["sudo", "wheel"]) == out


def test_build_and_apply_machine_files(tmp_path):
    hashed = "$6$" + "a" * 16 + "$" + "b" * 86
    cfg = Config(
        image="ghcr.io/projectbluefin/dakota:stable",
        disk="/dev/sda",
        hostname="mybox",
        locale="en_US.UTF-8",
        timezone="America/New_York",
        keymap="us",
        username="alice",
        user_password_hash=hashed,
        user_ssh_keys=[VALID_KEY],
        root_ssh_keys=[VALID_KEY],
        user_groups=["sudo", "wheel"],
        extra_etc_files={"motd": "Welcome\n"},
    )
    files = build_machine_files(
        cfg,
        password_hash=hashed,
        passwd_content="root:x:0:0::/root:/bin/bash\n",
        group_content="root:x:0:\nsudo:x:27:\nwheel:x:10:\n",
    )
    apply_machine_files(tmp_path, files)
    assert (tmp_path / "etc/hostname").read_text() == "mybox\n"
    assert (tmp_path / "etc/locale.conf").read_text() == "LANG=en_US.UTF-8\n"
    assert (tmp_path / "etc/vconsole.conf").read_text() == "KEYMAP=us\n"
    assert (tmp_path / "etc/localtime").is_symlink()
    assert (tmp_path / "etc/localtime").readlink() == Path("/usr/share/zoneinfo/America/New_York")
    assert "alice:x:1000:1000:: /home/alice:/bin/bash" in (tmp_path / "etc/passwd").read_text()
    assert f"alice:{hashed}:" in (tmp_path / "etc/shadow").read_text()
    assert "sudo:x:27:alice" in (tmp_path / "etc/group").read_text()
    assert (tmp_path / "home/alice/.ssh/authorized_keys").read_text() == VALID_KEY + "\n"
    assert (tmp_path / "etc/motd").read_text() == "Welcome\n"


def test_copy_network_profiles(tmp_path):
    source = tmp_path / "source"
    source.mkdir()
    profile = source / "MyWifi.nmconnection"
    profile.write_text("[connection]\nid=MyWifi\n", encoding="utf-8")
    (source / "ignore.txt").write_text("skip", encoding="utf-8")
    (source / "link.nmconnection").symlink_to(profile)
    deploy = tmp_path / "deploy"
    assert copy_network_profiles(deploy, source=source) == ["MyWifi.nmconnection"]
    dest = deploy / "etc/NetworkManager/system-connections/MyWifi.nmconnection"
    assert dest.read_text() == "[connection]\nid=MyWifi\n"
    assert dest.stat().st_mode & 0o777 == 0o600
    # Existing profiles in the target image are not overwritten.
    dest.write_text("existing", encoding="utf-8")
    assert copy_network_profiles(deploy, source=source) == []


def test_installer_check_image_offline_uses_podman_cache(valid_config, scripted_runner):
    output = json.dumps([{"Architecture": "amd64", "Os": "linux", "Id": "sha256:" + "c" * 64}])
    runner = scripted_runner({("podman", "image", "inspect"): (0, output, "")})
    valid_config.offline = True
    inspection = Installer(runner).check_image(valid_config)
    assert inspection.architecture == "amd64"
    assert not any(cmd[0] == "skopeo" for cmd in runner.history)


def test_installer_execute_dry_run(valid_config):
    runner = DryRunRunner()
    installer = Installer(runner)
    plan = build_plan(valid_config)
    installer.execute(plan, valid_config)
    assert any(cmd[0] == "podman" and "to-disk" in cmd for cmd in runner.history)
    assert not any(cmd[:3] == ("bootc", "install", "mount") for cmd in runner.history)


def test_installer_hasher_uses_openssl(valid_config, scripted_runner):
    hashed = "$6$" + "a" * 16 + "$" + "b" * 86
    lsblk = json.dumps(
        [
            {
                "children": [
                    {
                        "type": "part",
                        "parttype": "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709",
                        "path": "/dev/sda3",
                    }
                ]
            }
        ]
    )
    runner = scripted_runner({("openssl", "passwd"): (0, hashed, ""), ("lsblk",): (0, lsblk, "")})
    installer = Installer(runner)
    plan = build_plan(valid_config)
    valid_config.username = "alice"
    valid_config.user_password = "hunter2"
    installer.execute(plan, valid_config)
    assert any(cmd[:3] == ("openssl", "passwd", "-6") for cmd in runner.history)
