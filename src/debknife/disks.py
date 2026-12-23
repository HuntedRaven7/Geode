"""Block device discovery and GPT partition layout generation."""

from __future__ import annotations

import json
import re
from dataclasses import dataclass

from .runner import CommandRunner

ESP_GUID = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
BIOS_BOOT_GUID = "21686148-6449-6E6F-744E-656564454649"
ROOT_GUID_X86_64 = "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709"
ROOT_GUID_ARM64 = "B928921B-C57F-5BEE-AA60-A16B4A10F6C8"
ROOT_GUID_PPC64LE = "9E1A2D38-C612-4316-AA26-8B49521E5A8B"
HOME_GUID = "933AC7E1-2EB4-4F13-B844-0E14E2AEF915"
LINUX_GUID = "0FC63DAF-8483-4772-8E79-3D69D8477DE4"

ROOT_GUIDS = {ROOT_GUID_X86_64, ROOT_GUID_ARM64, ROOT_GUID_PPC64LE}
DEVICE_RE = re.compile(r"^/dev/[a-zA-Z0-9_./-]+$")


class DiskError(ValueError):
    """Invalid disk or layout parameters."""


def validate_device(device: str) -> str:
    if not isinstance(device, str) or not DEVICE_RE.fullmatch(device) or ".." in device:
        raise DiskError(f"invalid device path: {device!r}")
    return device


def partition_device(disk: str, number: int) -> str:
    """Return the kernel device name for a partition on ``disk``."""
    disk = validate_device(disk)
    suffix = "p" if re.search(r"\d$", disk) else ""
    return f"{disk}{suffix}{number}"


@dataclass(frozen=True)
class Partition:
    number: int
    name: str
    size: str  # sfdisk size field, e.g. "512M" or "" for remainder
    type_guid: str
    label: str = ""
    mountpoint: str = ""


@dataclass(frozen=True)
class DiskLayout:
    disk: str
    uefi: bool
    partitions: tuple[Partition, ...]
    sfdisk_script: str

    def device_for(self, name: str, luks_mapper: str = "debknife-root") -> str:
        for part in self.partitions:
            if part.name == name:
                if name == "root" and luks_mapper:
                    return f"/dev/mapper/{luks_mapper}"
                return partition_device(self.disk, part.number)
        raise DiskError(f"no partition named {name!r} in layout")

    def raw_device_for(self, name: str) -> str:
        for part in self.partitions:
            if part.name == name:
                return partition_device(self.disk, part.number)
        raise DiskError(f"no partition named {name!r} in layout")


def root_guid_for_arch(arch: str | None = None) -> str:
    import platform

    arch = arch or platform.machine()
    if arch in ("aarch64", "arm64"):
        return ROOT_GUID_ARM64
    if arch.startswith("ppc64"):
        return ROOT_GUID_PPC64LE
    return ROOT_GUID_X86_64


def build_layout(
    disk: str,
    *,
    uefi: bool = True,
    separate_boot: bool = False,
    home: bool = False,
    root_size: str = "",
    esp_size: str = "512M",
    arch: str | None = None,
) -> DiskLayout:
    """Generate a Discoverable Partitions Specification (DPS) compliant GPT layout.

    ``esp_size`` should be 2G for systemd-boot/UKI (composefs) stacks, which
    store the UKI kernel+initrd on the ESP; 512M is enough for GRUB2 setups.
    """
    validate_device(disk)
    for label, size in (("root size", root_size), ("ESP size", esp_size)):
        if size and not re.fullmatch(r"[0-9]+[KMGT]?", size):
            raise DiskError(f"invalid {label}: {size!r}")
    parts: list[Partition] = []
    number = 1
    if not uefi:
        parts.append(Partition(number, "bios", "1M", BIOS_BOOT_GUID))
        number += 1
    parts.append(Partition(number, "esp", esp_size, ESP_GUID, "EFI", "/boot/efi"))
    number += 1
    if separate_boot:
        parts.append(Partition(number, "boot", "1G", LINUX_GUID, "boot", "/boot"))
        number += 1
    parts.append(Partition(number, "root", root_size, root_guid_for_arch(arch), "rootfs", "/"))
    number += 1
    if home:
        parts.append(Partition(number, "home", "", HOME_GUID, "home", "/home"))

    lines = ["label: gpt"]
    for part in parts:
        lines.append(f",{part.size},{part.type_guid}")
    return DiskLayout(
        disk=disk, uefi=uefi, partitions=tuple(parts), sfdisk_script="\n".join(lines) + "\n"
    )


def list_disks(runner: CommandRunner) -> list[dict[str, object]]:
    """Query block devices via lsblk JSON output."""
    result = runner.run(["lsblk", "-J", "-b", "-o", "NAME,SIZE,TYPE,MODEL,TRAN,PATH"], check=False)
    if result.returncode != 0:
        return []
    try:
        data = json.loads(result.stdout)
    except json.JSONDecodeError:
        return []
    devices: list[dict[str, object]] = []
    for entry in data.get("blockdevices", []):
        if entry.get("type") != "disk":
            continue
        try:
            size = int(entry.get("size") or 0)
        except (TypeError, ValueError):
            size = 0
        if size <= 0:
            continue
        devices.append(
            {
                "name": entry.get("name", ""),
                "path": entry.get("path") or f"/dev/{entry.get('name', '')}",
                "size": size,
                "model": (entry.get("model") or "").strip(),
                "transport": entry.get("tran") or "",
            }
        )
    return devices


def root_from_lsblk_json(output: str) -> str:
    """Extract the DPS root partition path from ``lsblk -J`` output."""
    try:
        data = json.loads(output)
    except json.JSONDecodeError as exc:
        raise DiskError("invalid lsblk output") from exc

    def walk(node: dict[str, object]) -> list[dict[str, object]]:
        out: list[dict[str, object]] = []
        for child in node.get("children", []) or []:
            if isinstance(child, dict):
                if child.get("type") == "part":
                    out.append(child)
                out.extend(walk(child))
        return out

    parts: list[dict[str, object]] = []
    for entry in data if isinstance(data, list) else []:
        parts.extend(walk(entry))
    for part in parts:
        if str(part.get("parttype", "")).upper() in ROOT_GUIDS and part.get("path"):
            return str(part["path"])
    raise DiskError("no DPS root partition found")


def find_root_partition(runner: CommandRunner, disk: str) -> str:
    """Locate the DPS root partition on ``disk`` after a guided bootc install."""
    validate_device(disk)
    result = runner.run(["lsblk", "-J", "-o", "NAME,TYPE,PARTTYPE,PATH", disk], check=False)
    if result.returncode != 0:
        raise DiskError(f"cannot inspect partitions on {disk}")
    return root_from_lsblk_json(result.stdout)
