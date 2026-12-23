# Image compatibility

debknife is **target-distro agnostic**: it never installs Debian packages into the target OS. All partitioning, `bootc install`, and machine-local `/etc` injection work on any bootc-compatible OCI image (Debian, Fedora/Bluefin, Arch/blueprint, etc.). The live ISO itself is Debian 13 `trixie` amd64, so only the installer's *host* environment is Debian.

## What an image must provide

| Requirement | Why |
| --- | --- |
| `/usr/bin/bootc` (or `/bin/bootc`) | `bootc install` runs from inside the target container; debknife's pre-install probe warns/fails early if missing. |
| Linux kernel + matching OCI architecture | `skopeo inspect` checks `Os=linux` and `Architecture` against the host (`amd64` on the amd64 ISO). |
| `/bin/sh` (for the read-only marker probe) | If absent, debknife warns and lets bootc determine the backend at install time. |
| Init system reading `/etc/hostname`, `/etc/locale.conf`, `/etc/vconsole.conf`, `/etc/localtime`, `/etc/passwd`, `/etc/shadow`, `/etc/group` | systemd-based images (Debian, Fedora, Arch) all do. |
| SSH daemon enabled in the image if you want remote login | debknife injects root/user authorized keys but does not enable `sshd` in the image. |
| NetworkManager if you want live Wi-Fi profiles copied | `copy_network_profiles = true` copies `.nmconnection` files into `/etc/NetworkManager/system-connections/` of the deployment. |

## Arch Linux images (blueprint, Hera, Olympus, etc.)

Arch-based bootc images work out of the box with debknife:

- The installer probes `/usr/bin/bootc`, UKIs, and `/usr/lib/composefs/setup-root-conf.toml` the same way as any other image; sealed Arch composefs/UKI images are detected as `composefs` and get a **2 GiB ESP + DPS root** layout (systemd-boot/UKI).
- `user_groups` defaults to `["sudo", "wheel"]`, which covers Arch's `wheel` admin group (the extra `sudo` group is harmless; override with `user_groups = ["wheel"]` if you want Arch-only defaults).
- `openssl passwd -6 -stdin`, NetworkManager profile copying, and `/etc` injection via `bootc install mount --sysroot … --latest` are all distro-neutral.
- Example:
  ```toml
  image = "ghcr.io/your-org/arch-bootc:latest"
  disk = "/dev/sda"
  acknowledge_destructive = true
  username = "alice"
  user_groups = ["wheel"]
  root_ssh_keys = ["ssh-ed25519 AAAA... user@host"]
  ```

## Other known stacks

| Stack | Boot stack debknife uses (manual mode) |
| --- | --- |
| **Dakota** (sealed composefs, systemd-boot + UKI) | 2 GiB FAT32 ESP + DPS root, `--composefs-backend` chosen by the image |
| **Bluefin / Bazzite** (GRUB2, XFS or Btrfs) | 512 MiB ESP + ext4 `/boot` + root (GRUB cannot read modern XFS features) |
| **Arch / Debian / Fedora composefs with UKI** | 2 GiB ESP + DPS root |

If you need to force a specific stack, set `bootloader = "systemd"` or `bootloader = "grub"` in config. Bootc itself always makes the final composefs-vs-ostree backend decision from the image; debknife only uses its probe for the summary and ESP/`/boot` layout.

## CPU architectures

The installer `.deb` is `Architecture: all` and the Python code handles `amd64`, `arm64`/`aarch64`, `ppc64le`, `s390x`, and `riscv64` host architectures (OCI arch check + DPS root GUID). However, **the published live ISO is amd64 only** because the Gems APT repo currently publishes `arch=amd64` packages (`bootc`, `bootupd`, `composefs`). An arm64 live ISO would need an arm64 source for those packages.
