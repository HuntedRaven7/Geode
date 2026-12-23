from __future__ import annotations

import pytest

from conftest import VALID_KEY
from debknife.commands import (
    BOOTC_CONTAINER_ARGS,
    OFFLINE_TAG,
    boot_stack,
    build_plan,
    dedup_keys,
    image_source_steps,
)
from debknife.config import Config
from debknife.image import ImageInspection, ImageMarkers, parse_image_ref
from debknife.installer import InstallError, resolve_argv


def step(plan, name):
    return next(s for s in plan.steps if s.name == name)


def test_guided_plan_follows_image_default(valid_config):
    plan = build_plan(valid_config, uefi=True)
    assert plan.mode == "guided"
    assert plan.layout is None
    assert plan.steps[0].argv == (
        "podman",
        "pull",
        "ghcr.io/projectbluefin/dakota:stable",
    )
    bootc = step(plan, "bootc-install").argv
    assert bootc[: len(BOOTC_CONTAINER_ARGS)] == BOOTC_CONTAINER_ARGS
    assert "bootc" in bootc
    assert "to-disk" in bootc
    assert "--wipe" in bootc
    assert "--filesystem" not in " ".join(bootc)
    assert "--root-ssh-authorized-keys=/run/debknife/authorized_keys" in bootc
    assert bootc[-1] == "/dev/sda"
    assert plan.steps[-1].argv == ("umount", "-R", "/mnt/debknife-target")
    assert step(plan, "find-root").capture == "ROOT_DEV"


def test_guided_plan_with_explicit_filesystem_and_tpm2_luks(valid_config):
    valid_config.filesystem = "xfs"
    valid_config.encryption = "tpm2-luks"
    plan = build_plan(valid_config)
    bootc = " ".join(step(plan, "bootc-install").argv)
    assert "--filesystem=xfs" in bootc
    assert "--block-setup=tpm2-luks" in bootc


def test_manual_plan_with_luks_and_custom_fs(valid_config):
    valid_config.install_mode = "manual"
    valid_config.filesystem = "btrfs"
    valid_config.encryption = "luks"
    valid_config.luks_passphrase = "correct horse battery staple"
    valid_config.kargs = ["console=ttyS0,115200"]
    plan = build_plan(valid_config, uefi=False, arch="x86_64")
    assert plan.mode == "manual"
    assert plan.layout is not None
    assert plan.filesystem == "btrfs"
    names = [s.name for s in plan.steps]
    assert names.index("partition") < names.index("luks-format") < names.index("format-root")
    assert step(plan, "partition").stdin == plan.layout.sfdisk_script
    assert "mkfs.btrfs" in step(plan, "format-root").argv
    assert "debknife-root" in step(plan, "luks-open").argv
    bootc = " ".join(step(plan, "bootc-install").argv)
    assert "to-filesystem" in bootc
    assert "--root-mount-spec=UUID=${ROOT_UUID}" in bootc
    assert "--boot-mount-spec=UUID=${BOOT_UUID}" in bootc
    assert "--karg=root=UUID=${ROOT_UUID}" in bootc
    assert "--karg=rd.luks.uuid=UUID=${LUKS_UUID}" in bootc
    assert "--karg=console=ttyS0,115200" in bootc
    assert step(plan, "luks-close").argv == ("cryptsetup", "close", "debknife-root")


def test_ext4_verity_flag(valid_config):
    valid_config.install_mode = "manual"
    valid_config.filesystem = "ext4"
    plan = build_plan(valid_config)
    assert step(plan, "format-root").argv[:4] == ("mkfs.ext4", "-O", "verity", "-F")


def test_auth_pull_secret_and_target_imgref(valid_config):
    valid_config.pull_secret = "/run/debknife/auth.json"
    valid_config.target_imgref = "ghcr.io/org/mirror:stable"
    plan = build_plan(valid_config)
    assert "--authfile" in step(plan, "pull").argv
    assert "--target-imgref=ghcr.io/org/mirror:stable" in step(plan, "bootc-install").argv


def test_dedup_keys():
    cfg = Config(root_ssh_keys=[VALID_KEY], user_ssh_keys=[VALID_KEY, "other"])
    assert dedup_keys(cfg) == [VALID_KEY, "other"]


def test_no_image_raises():
    with pytest.raises(ValueError, match="no image"):
        build_plan(Config(image=None, disk="/dev/sda"))


def test_boot_stack_dakota_composefs_2g_esp(valid_config):
    valid_config.install_mode = "manual"
    valid_config.filesystem = "btrfs"
    inspection = ImageInspection(
        ref=parse_image_ref(valid_config.image), markers=ImageMarkers(has_uki=True)
    )
    assert boot_stack(valid_config, inspection) == ("systemd-boot", "2G", False)
    plan = build_plan(valid_config, inspection)
    assert plan.layout is not None
    assert plan.layout.partitions[0].size == "2G"
    assert [p.name for p in plan.layout.partitions] == ["esp", "root"]
    assert not any(s.name == "format-boot" for s in plan.steps)


def test_boot_stack_grub2_xfs_separate_ext4_boot(valid_config):
    valid_config.install_mode = "manual"
    valid_config.filesystem = "xfs"
    assert boot_stack(valid_config) == ("grub2", "512M", True)
    plan = build_plan(valid_config)
    assert plan.layout is not None
    assert plan.layout.partitions[0].size == "512M"
    assert [p.name for p in plan.layout.partitions] == ["esp", "boot", "root"]
    assert step(plan, "format-boot").argv[:4] == ("mkfs.ext4", "-O", "verity", "-F")
    assert "--boot-mount-spec=UUID=${BOOT_UUID}" in step(plan, "bootc-install").argv


def test_offline_cached_registry_image(valid_config):
    valid_config.offline = True
    steps, image, day2 = image_source_steps(valid_config, parse_image_ref(valid_config.image))
    assert [s.name for s in steps] == ["check-local-image"]
    assert steps[0].argv == ("podman", "image", "exists", valid_config.image)
    assert image == valid_config.image and day2 is None
    plan = build_plan(valid_config)
    assert plan.steps[0].name == "check-local-image"
    assert not any(s.name == "pull" for s in plan.steps)


def test_offline_local_oci_image(valid_config):
    cfg = Config(
        image="oci:/opt/debknife/image:latest",
        disk="/dev/sda",
        root_ssh_keys=[VALID_KEY],
        target_imgref="ghcr.io/projectbluefin/dakota:stable",
    )
    steps, image, day2 = image_source_steps(cfg, parse_image_ref(cfg.image))
    assert [s.name for s in steps] == ["import-local-image"]
    assert steps[0].argv == (
        "skopeo",
        "copy",
        "oci:/opt/debknife/image:latest",
        f"containers-storage:{OFFLINE_TAG}",
    )
    assert image == OFFLINE_TAG
    assert day2 == "ghcr.io/projectbluefin/dakota:stable"
    plan = build_plan(cfg)
    assert (
        "--target-imgref=ghcr.io/projectbluefin/dakota:stable" in step(plan, "bootc-install").argv
    )
    assert OFFLINE_TAG in step(plan, "bootc-install").argv


def test_resolve_argv_rejects_unresolved_placeholders():
    assert resolve_argv(("mount", "${ROOT_DEV}", "/target"), {"ROOT_DEV": "/dev/sda2"}) == (
        "mount",
        "/dev/sda2",
        "/target",
    )
    with pytest.raises(InstallError, match="unresolved placeholder"):
        resolve_argv(("mount", "${ROOT_DEV}", "/target"), {})
