"""Tests for destructive-disk safety guards."""

from __future__ import annotations

import pytest

from conftest import ScriptedRunner
from debknife.safety import (
    SafetyError,
    booted_disks,
    check_target_disk,
    confirm_disk_wipe,
    normalize_device,
    parse_cmdline,
    parse_mountinfo,
)

MOUNTINFO = (
    "25 20 8:1 / / rw,relatime shared:1 - ext4 /dev/vdb2 rw,errors=remount-ro\n"
    "30 25 8:2 / /boot rw,relatime - ext4 /dev/vdb1 rw\n"
    "40 25 0:45 / /run/initramfs/live rw,nosuid - iso9660 /dev/sr0 ro\n"
    "50 25 0:46 / / rw,relatime - overlay overlay rw,lowerdir=/dev/vdb3:/rom\n"
)


def test_normalize_device_partitions():
    assert normalize_device("/dev/sda2") == "/dev/sda"
    assert normalize_device("/dev/nvme0n1p3") == "/dev/nvme0n1"
    assert normalize_device("/dev/mmcblk0p1") == "/dev/mmcblk0"


def test_parse_mountinfo_and_cmdline():
    devices = parse_mountinfo(MOUNTINFO)
    assert "/dev/vdb2" in devices
    assert "/dev/vdb1" in devices
    assert "/dev/sr0" in devices
    assert "/dev/vdb3" in devices
    assert parse_cmdline("BOOT_IMAGE=/vmlinuz root=/dev/vdb2 live-media=/dev/sr0 quiet") == {
        "/dev/vdb2",
        "/dev/sr0",
    }


def test_booted_disks_explicit_inputs():
    assert booted_disks(mountinfo=MOUNTINFO, cmdline="root=/dev/vdb2") == {"/dev/vdb", "/dev/sr0"}


def test_check_target_disk_blocks_booted_media():
    issues = check_target_disk("/dev/vdb", mountinfo=MOUNTINFO, cmdline="root=/dev/vdb2")
    assert issues and "refusing to overwrite" in issues[0]
    assert check_target_disk("/dev/sda", mountinfo=MOUNTINFO, cmdline="root=/dev/vdb2") == []
    assert check_target_disk("/dev/sr0", mountinfo=MOUNTINFO, cmdline="") != []
    assert check_target_disk("/dev/../etc", mountinfo="", cmdline="") != []


def test_check_target_disk_resolves_dm_parent():
    runner = ScriptedRunner({("lsblk",): (0, "/dev/vdb\n", "")})
    assert check_target_disk("/dev/mapper/vg-root", runner, mountinfo=MOUNTINFO, cmdline="") != []
    assert check_target_disk("/dev/mapper/vg-data", runner, mountinfo="", cmdline="") == []


def test_confirm_disk_wipe_exact_match():
    confirm_disk_wipe("/dev/sda", "/dev/sda")
    with pytest.raises(SafetyError, match="type '/dev/sda' exactly"):
        confirm_disk_wipe("/dev/sda", "/dev/sdb")
    with pytest.raises(SafetyError):
        confirm_disk_wipe("/dev/sda", "")
