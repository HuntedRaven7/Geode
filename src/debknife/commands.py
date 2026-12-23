"""Pure generation of the bootc install command plan."""

from __future__ import annotations

from collections.abc import Mapping
from dataclasses import dataclass, field

from .config import Config
from .disks import DiskLayout, build_layout, validate_device
from .image import ImageInspection, ImageRef, auth_args, parse_image_ref, tls_args

STAGING_PLACEHOLDER = "${STAGING_DIR}"
BOOTC_CONTAINER_ARGS = (
    "podman",
    "run",
    "--rm",
    "--privileged",
    "--pid=host",
    "--ipc=host",
    "--security-opt",
    "label=type:unconfined_t",
    "-v",
    "/var/lib/containers:/var/lib/containers",
    "-v",
    "/dev:/dev",
)


@dataclass(frozen=True)
class Step:
    """One executable step of the install plan (argv only, never a shell string)."""

    name: str
    argv: tuple[str, ...]
    description: str = ""
    stdin: str | None = None
    stage_files: Mapping[str, str] = field(default_factory=dict)
    capture: str | None = None  # store captured stdout in the install context
    sensitive: bool = False


@dataclass(frozen=True)
class InstallPlan:
    steps: tuple[Step, ...]
    mode: str
    target_root: str
    staging_dir: str
    layout: DiskLayout | None
    filesystem: str | None
    image_ref: ImageRef

    def summary_lines(self) -> list[str]:
        return [f"{step.name}: {' '.join(step.argv)}" for step in self.steps]


def dedup_keys(config: Config) -> list[str]:
    """Return unique non-empty SSH public keys provided in the config."""
    return list(
        dict.fromkeys(
            k.strip() for k in [*config.root_ssh_keys, *config.user_ssh_keys] if k.strip()
        )
    )


CONTAINER_KEYS_PATH = "/run/debknife/authorized_keys"


def bootc_flags(config: Config) -> list[str]:
    """Flags shared by both ``bootc install to-disk`` and ``to-filesystem``."""
    flags: list[str] = []
    keys = dedup_keys(config)
    if keys:
        flags.append(f"--root-ssh-authorized-keys={CONTAINER_KEYS_PATH}")
    if config.target_imgref:
        flags.append(f"--target-imgref={config.target_imgref}")
    if config.bootloader:
        flags.append(f"--bootloader={config.bootloader}")
    for karg in config.kargs:
        flags.append(f"--karg={karg}")
    return flags


def _container_argv(
    ref: ImageRef,
    *,
    staging: bool = True,
    target_root: str | None = None,
) -> list[str]:
    argv = list(BOOTC_CONTAINER_ARGS)
    if staging:
        argv.extend(["-v", f"{STAGING_PLACEHOLDER}:/run/debknife:ro"])
    if target_root:
        argv.extend(["-v", f"{target_root}:{target_root}"])
    argv.append(ref.podman_ref)
    return argv


def _mkfs_argv(filesystem: str, device: str, label: str) -> tuple[str, ...]:
    if filesystem == "ext4":
        # -O verity is required for composefs strict fs-verity enforcement.
        return ("mkfs.ext4", "-O", "verity", "-F", "-L", label, device)
    if filesystem == "xfs":
        return ("mkfs.xfs", "-f", "-L", label, device)
    if filesystem == "btrfs":
        return ("mkfs.btrfs", "-f", "-L", label, device)
    raise ValueError(f"unsupported filesystem: {filesystem}")


def build_plan(
    config: Config,
    inspection: ImageInspection | None = None,
    *,
    uefi: bool = True,
    arch: str | None = None,
    target_root: str = "/mnt/debknife-target",
    staging_dir: str = STAGING_PLACEHOLDER,
) -> InstallPlan:
    """Build a deterministic, shell-free command plan for ``config``.

    Guided installs let bootc partition the disk (``to-disk``). Manual installs,
    passphrase LUKS, or explicit filesystems prepare the filesystem externally
    and call ``bootc install to-filesystem``.
    """
    if not config.image:
        raise ValueError("no image configured")
    ref = parse_image_ref(config.image)
    disk = validate_device(config.disk or "")
    mode = config.effective_install_mode()
    auth = auth_args(config.pull_secret)
    keys = dedup_keys(config)
    stage_files: dict[str, str] = {}
    if keys:
        stage_files["authorized_keys"] = "\n".join(keys) + "\n"
    flags = bootc_flags(config)

    steps: list[Step] = []
    steps.append(
        Step(
            "pull",
            ("podman", "pull", *auth, *tls_args(ref), ref.podman_ref),
            "Pull the target bootc container image",
            sensitive=bool(config.pull_secret),
        )
    )

    layout: DiskLayout | None = None
    if mode == "guided" and config.encryption != "luks":
        to_disk_flags = list(flags)
        if config.encryption == "tpm2-luks":
            to_disk_flags.append("--block-setup=tpm2-luks")
        if config.filesystem:
            to_disk_flags.append(f"--filesystem={config.filesystem}")
        steps.append(
            Step(
                "bootc-install",
                (
                    *_container_argv(ref),
                    "bootc",
                    "install",
                    "to-disk",
                    "--wipe",
                    *to_disk_flags,
                    disk,
                ),
                "Install bootc image to disk using the image's own layout",
                stage_files=stage_files,
                sensitive=bool(keys or config.pull_secret),
            )
        )
        steps.append(Step("udev-settle", ("udevadm", "settle"), "Wait for device nodes"))
        steps.append(
            Step(
                "find-root",
                ("lsblk", "-J", "-o", "NAME,TYPE,PARTTYPE,PATH", disk),
                "Discover the DPS root partition",
                capture="ROOT_DEV",
            )
        )
        steps.append(Step("mkdir-target", ("mkdir", "-p", target_root), "Create target mountpoint"))
        steps.append(
            Step(
                "mount-target",
                ("mount", "-o", "rw", "${ROOT_DEV}", target_root),
                "Mount installed root filesystem read-write for configuration",
            )
        )
        filesystem = None
    else:
        filesystem = config.filesystem or "ext4"
        luks = config.encryption == "luks"
        separate_boot = luks
        layout = build_layout(
            disk,
            uefi=uefi,
            separate_boot=separate_boot,
            home=False,
            arch=arch,
        )
        root_raw = layout.raw_device_for("root")
        root_dev = layout.device_for("root", luks_mapper="debknife-root" if luks else "")
        esp_dev = layout.raw_device_for("esp")

        steps.append(
            Step(
                "partition",
                ("sfdisk", "--wipe", "always", disk),
                "Write GPT partition table",
                stdin=layout.sfdisk_script,
            )
        )
        steps.append(Step("udev-settle", ("udevadm", "settle"), "Wait for partition device nodes"))
        steps.append(
            Step(
                "format-esp",
                ("mkfs.fat", "-F32", "-n", "EFI", esp_dev),
                "Format EFI system partition",
            )
        )
        if separate_boot:
            boot_dev = layout.raw_device_for("boot")
            steps.append(
                Step(
                    "format-boot",
                    *(_mkfs_argv("ext4", boot_dev, "boot"),),
                    "Format /boot",
                )
            )
        if luks:
            if not config.luks_passphrase:
                raise ValueError("LUKS passphrase is required")
            stage_files["luks.key"] = config.luks_passphrase
            keyfile = f"{STAGING_PLACEHOLDER}/luks.key"
            steps.append(
                Step(
                    "luks-format",
                    (
                        "cryptsetup",
                        "luksFormat",
                        "--type",
                        "luks2",
                        "--batch-mode",
                        "--key-file",
                        keyfile,
                        root_raw,
                    ),
                    "Encrypt root partition with LUKS2",
                    stage_files=stage_files,
                    sensitive=True,
                )
            )
            steps.append(
                Step(
                    "luks-open",
                    ("cryptsetup", "open", root_raw, "debknife-root", "--key-file", keyfile),
                    "Open encrypted root",
                    sensitive=True,
                )
            )
            steps.append(
                Step(
                    "blkid-luks",
                    ("blkid", "-s", "UUID", "-o", "value", root_raw),
                    "Read LUKS UUID",
                    capture="LUKS_UUID",
                )
            )
        steps.append(
            Step(
                "format-root",
                _mkfs_argv(filesystem, root_dev, "rootfs"),
                f"Format root filesystem as {filesystem}",
            )
        )
        steps.append(
            Step(
                "blkid-root",
                ("blkid", "-s", "UUID", "-o", "value", root_dev),
                "Read root UUID",
                capture="ROOT_UUID",
            )
        )
        steps.append(Step("mkdir-target", ("mkdir", "-p", target_root), "Create target mountpoint"))
        steps.append(Step("mount-root", ("mount", root_dev, target_root), "Mount root filesystem"))
        steps.append(
            Step("mkdir-efi", ("mkdir", "-p", f"{target_root}/boot/efi"), "Create EFI mountpoint")
        )
        steps.append(
            Step(
                "blkid-esp",
                ("blkid", "-s", "UUID", "-o", "value", esp_dev),
                "Read ESP UUID",
                capture="ESP_UUID",
            )
        )
        steps.append(
            Step(
                "mount-efi",
                ("mount", esp_dev, f"{target_root}/boot/efi"),
                "Mount EFI system partition",
            )
        )
        if separate_boot:
            boot_dev = layout.raw_device_for("boot")
            steps.append(
                Step(
                    "blkid-boot",
                    ("blkid", "-s", "UUID", "-o", "value", boot_dev),
                    "Read /boot UUID",
                    capture="BOOT_UUID",
                )
            )
            steps.append(
                Step("mount-boot", ("mount", boot_dev, f"{target_root}/boot"), "Mount /boot")
            )

        fs_flags = list(flags)
        fs_flags.append("--root-mount-spec=UUID=${ROOT_UUID}")
        fs_flags.append("--karg=root=UUID=${ROOT_UUID}")
        if separate_boot:
            fs_flags.append("--boot-mount-spec=UUID=${BOOT_UUID}")
        if luks:
            fs_flags.append("--karg=rd.luks.uuid=UUID=${LUKS_UUID}")
        steps.append(
            Step(
                "bootc-install",
                (
                    *_container_argv(ref, target_root=target_root),
                    "bootc",
                    "install",
                    "to-filesystem",
                    *fs_flags,
                    target_root,
                ),
                "Install bootc image into prepared filesystem",
                stage_files=stage_files,
                sensitive=bool(keys or config.pull_secret),
            )
        )

    steps.append(
        Step(
            "finalize",
            ("bootc", "install", "finalize", f"--sysroot={target_root}"),
            "Run bootc install final checks",
            sensitive=False,
        )
    )
    steps.append(Step("umount-target", ("umount", "-R", target_root), "Unmount target filesystem"))
    if config.encryption == "luks":
        steps.append(
            Step("luks-close", ("cryptsetup", "close", "debknife-root"), "Close encrypted root")
        )

    return InstallPlan(
        steps=tuple(steps),
        mode=mode,
        target_root=target_root,
        staging_dir=staging_dir,
        layout=layout,
        filesystem=filesystem,
        image_ref=ref,
    )
