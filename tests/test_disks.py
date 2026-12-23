from __future__ import annotations

import json

import pytest

from conftest import ScriptedRunner
from debknife.disks import (
    BIOS_BOOT_GUID,
    ESP_GUID,
    HOME_GUID,
    ROOT_GUID_X86_64,
    DiskError,
    build_layout,
    find_root_partition,
    list_disks,
    partition_device,
    root_from_lsblk_json,
    validate_device,
)


def test_partition_device_naming():
    assert partition_device("/dev/sda", 1) == "/dev/sda1"
    assert partition_device("/dev/nvme0n1", 3) == "/dev/nvme0n1p3"
    assert partition_device("/dev/mmcblk0", 2) == "/dev/mmcblk0p2"


@pytest.mark.parametrize("bad", ["/dev/sda;rm", "/dev/../etc/passwd", "/tmp/loop", "sda"])
def test_validate_device_rejects_bad_paths(bad):
    with pytest.raises(DiskError):
        validate_device(bad)


def test_guided_uefi_layout():
    layout = build_layout("/dev/sda", uefi=True, arch="x86_64")
    assert [p.name for p in layout.partitions] == ["esp", "root"]
    assert [p.type_guid for p in layout.partitions] == [ESP_GUID, ROOT_GUID_X86_64]
    assert layout.sfdisk_script == f"label: gpt\n,512M,{ESP_GUID}\n,,{ROOT_GUID_X86_64}\n"
    assert layout.raw_device_for("root") == "/dev/sda2"


def test_manual_bios_luks_layout():
    layout = build_layout("/dev/nvme0n1", uefi=False, separate_boot=True, home=True, arch="x86_64")
    assert [p.name for p in layout.partitions] == ["bios", "esp", "boot", "root", "home"]
    assert layout.partitions[0].type_guid == BIOS_BOOT_GUID
    assert layout.partitions[-1].type_guid == HOME_GUID
    assert layout.raw_device_for("boot") == "/dev/nvme0n1p3"
    assert layout.device_for("root", luks_mapper="debknife-root") == "/dev/mapper/debknife-root"
    assert layout.raw_device_for("root") == "/dev/nvme0n1p4"


def test_list_disks(scripted_runner):
    output = json.dumps(
        {
            "blockdevices": [
                {
                    "name": "sda",
                    "path": "/dev/sda",
                    "type": "disk",
                    "size": 1024**3,
                    "model": "Disk",
                    "tran": "sata",
                },
                {"name": "sda1", "type": "part", "size": 512 * 1024**2},
                {"name": "loop0", "type": "loop", "size": 0},
            ]
        }
    )
    runner = ScriptedRunner({("lsblk",): (0, output, "")})
    disks = list_disks(runner)
    assert len(disks) == 1
    assert disks[0]["path"] == "/dev/sda"


def test_root_from_lsblk_json_and_find():
    output = json.dumps(
        [
            {
                "name": "sda",
                "children": [
                    {
                        "name": "sda1",
                        "type": "part",
                        "parttype": ESP_GUID.lower(),
                        "path": "/dev/sda1",
                    },
                    {
                        "name": "sda3",
                        "type": "part",
                        "parttype": ROOT_GUID_X86_64.lower(),
                        "path": "/dev/sda3",
                    },
                ],
            }
        ]
    )
    assert root_from_lsblk_json(output) == "/dev/sda3"
    runner = ScriptedRunner({("lsblk",): (0, output, "")})
    assert find_root_partition(runner, "/dev/sda") == "/dev/sda3"


def test_root_from_lsblk_json_no_root():
    with pytest.raises(DiskError):
        root_from_lsblk_json(json.dumps([{"name": "sda", "children": []}]))
