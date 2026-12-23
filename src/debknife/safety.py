"""Guards against wiping the booted system or the running live installation media."""

from __future__ import annotations

import os
import re
from pathlib import Path

from .runner import CommandRunner

DEV_RE = re.compile(r"/dev/[A-Za-z0-9_./-]+")
PARTITION_RES = (
    re.compile(r"^(/dev/(?:sd|vd|xvd|hd)[a-z])\d+$"),
    re.compile(r"^(/dev/mmcblk\d+)p\d+$"),
    re.compile(r"^(/dev/nvme\d+n\d+)p\d+$"),
    re.compile(r"^(/dev/loop\d+)p\d+$"),
)
BOOTED_MOUNTPOINTS = frozenset(
    {
        "/",
        "/boot",
        "/boot/efi",
        "/run/initramfs/live",
        "/lib/live/mount",
        "/live",
        "/isodevice",
        "/cdrom",
    }
)


class SafetyError(RuntimeError):
    """The requested target disk is unsafe to overwrite."""


def normalize_device(device: str) -> str:
    """Resolve symlinks and strip a partition suffix to get the parent disk path."""
    path = os.path.realpath(device)
    if path.startswith("/dev/mapper/") or re.search(r"/dm-\d+$", path):
        return path
    for pattern in PARTITION_RES:
        match = pattern.fullmatch(path)
        if match:
            return match.group(1)
    return path


def disk_for_device(device: str, runner: CommandRunner | None = None) -> str:
    """Map a device (or partition/LVM device) to its underlying disk."""
    base = normalize_device(device)
    if runner is not None and (base.startswith("/dev/mapper/") or re.search(r"/dm-\d+$", base)):
        result = runner.run(["lsblk", "-no", "PKNAME", base], check=False)
        parent = result.stdout.strip().splitlines()
        if parent and parent[0].startswith("/dev/"):
            return normalize_device(parent[0])
    return base


def parse_mountinfo(text: str) -> set[str]:
    """Extract device paths referenced by important mountpoints in mountinfo."""
    devices: set[str] = set()
    for line in text.splitlines():
        fields = line.split()
        if len(fields) < 10 or " - " not in line:
            continue
        # Only inspect mountinfo lines for the mountpoints that matter; device
        # paths may appear as source or inside overlay lowerdir/upperdir options.
        if fields[4] not in BOOTED_MOUNTPOINTS and not any(mp in line for mp in BOOTED_MOUNTPOINTS):
            continue
        for token in re.findall(r"/dev/[A-Za-z0-9_./-]+", line):
            devices.add(token.rstrip("),:"))
    return devices


def parse_cmdline(text: str) -> set[str]:
    """Extract device paths from kernel command line boot parameters."""
    devices: set[str] = set()
    for token in text.replace('"', " ").split():
        for key in ("root=", "live-media=", "cdrom-device=", "BOOT_IMAGE="):
            if token.startswith(key):
                devices.update(DEV_RE.findall(token))
    return devices


def booted_disks(
    runner: CommandRunner | None = None,
    *,
    mountinfo: str | None = None,
    cmdline: str | None = None,
) -> set[str]:
    """Return the set of base disks backing the running/live system."""
    if mountinfo is None:
        mountinfo = os.environ.get("DEBKNIFE_MOUNTINFO")
        if mountinfo is None:
            try:
                mountinfo = Path("/proc/self/mountinfo").read_text(encoding="utf-8")
            except OSError:
                mountinfo = ""
    if cmdline is None:
        cmdline = os.environ.get("DEBKNIFE_CMDLINE")
        if cmdline is None:
            try:
                cmdline = Path("/proc/cmdline").read_text(encoding="utf-8")
            except OSError:
                cmdline = ""

    devices = parse_mountinfo(mountinfo) | parse_cmdline(cmdline)
    return {disk_for_device(dev, runner) for dev in devices}


def check_target_disk(
    disk: str,
    runner: CommandRunner | None = None,
    *,
    mountinfo: str | None = None,
    cmdline: str | None = None,
    extra_booted: set[str] | None = None,
) -> list[str]:
    """Return reasons why ``disk`` must not be wiped, or an empty list if safe."""
    target = disk_for_device(disk, runner)
    if not target.startswith("/dev/") or ".." in target:
        return [f"invalid target device: {disk!r}"]
    booted = booted_disks(runner, mountinfo=mountinfo, cmdline=cmdline)
    if extra_booted:
        booted |= {disk_for_device(d, runner) for d in extra_booted}
    if target in booted:
        return [
            f"refusing to overwrite {disk}: it backs the running system or live media "
            f"(detected booted disk {target})"
        ]
    return []


def require_block_device(disk: str) -> None:
    """Ensure ``disk`` exists and is a block device (host execution only)."""
    import stat

    try:
        st = os.stat(disk)
    except OSError as exc:
        raise SafetyError(f"target disk {disk} does not exist: {exc}") from exc
    if not stat.S_ISBLK(st.st_mode):
        raise SafetyError(f"target {disk} is not a block device")


def confirm_disk_wipe(disk: str, typed: str | None) -> None:
    """Require the exact device path to be typed before a destructive install."""
    if typed != disk:
        raise SafetyError(f"type '{disk}' exactly to confirm destructive installation")
