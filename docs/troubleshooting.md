# Troubleshooting

## Image checks

**`cannot inspect ...: manifest unknown` / `unauthorized`**
The reference is wrong, the tag doesn't exist, or the registry requires auth. Supply a pull secret in the TUI's "User & keys" screen or as `pull_secret = "/path/to/auth.json"` in config (podman/skopeo auth file format). For private registries on the live ISO, place the auth file at `/live/debknife/auth.json` and reference it in `/live/debknife/config.toml`.

**`image architecture is 'arm64', host is 'amd64'`**
The container doesn't match the live ISO architecture (`amd64`). Use a multi-arch image tag or the correct ISO build.

**`does not contain /usr/bin/bootc`**
The image is a normal OCI app container, not a bootc OS image. Images must include the `bootc` binary for `bootc install` to work.

**Local/insecure registry**
Loopback registries (`localhost`, `127.0.0.1`, `[::1]`) automatically get `--tls-verify=false` for `skopeo` and `podman`. Remote plain-HTTP registries must be configured in `/etc/containers/registries.conf` (`insecure = true`).

## Composefs / fs-verity

**`ext4 created without -O verity` / strict composefs boot failure**
The composefs backend with strict fs-verity requires an fs-verity-capable root filesystem. debknife formats manual-mode ext4 roots with `mkfs.ext4 -O verity`; guided `bootc install to-disk` creates ext4 with verity automatically. XFS gets the `?` marker (fs-verity optional) automatically from bootc, but cannot satisfy sealed/strict images. If an installed system stops in `bootc-root-setup.service` complaining about a strict entry without fs-verity, see the [bootc composefs guide](https://bootc.dev/bootc/bootc-composefs.7.html#strict-boot-entries-without-fs-verity).

**Backend selection**
debknife does not force `--composefs-backend`: bootc chooses composefs when the image ships a UKI or `/usr/lib/composefs/setup-root-conf.toml` without ostree `prepare-root.conf`, and ostree otherwise. The TUI summary shows the detected backend and digest before install.

## Offline installs & Wi-Fi

**`image ... is not cached locally for offline install`**
With `offline = true` and a registry image ref, debknife requires the image to already exist in podman storage on the live ISO. Either bake an OCI layout with `DEBKNIFE_OFFLINE_IMAGE=/path/to/oci-layout ./iso/build.sh` (which sets `image = "oci:/opt/debknife/image:latest"` and `offline = true`), or prepull the image into the ISO's container storage. `--target-imgref` can still name the registry for day-2 `bootc upgrade`.

**Wi-Fi works in the live session but not after reboot**
By default `copy_network_profiles = true` copies `/etc/NetworkManager/system-connections/*.nmconnection` (including passphrases, mode 0600) from the live session into the installed deployment's `/etc/NetworkManager/system-connections/`. Disable it with `copy_network_profiles = false`, or make sure the profiles exist when connecting via `nmcli` before install.

## Disk & safety

**`refusing to overwrite ... it backs the running system or live media`**
The target disk backs `/`, `/boot`, `/boot/efi`, the live ISO loop/mount, or the kernel `root=`/`live-media=` device. This guard cannot be bypassed, even with `acknowledge_destructive = true`. Boot from a different device or choose another disk.

**`unattended disk wipe requires acknowledge_destructive = true`**
Unattended mode never wipes a disk implicitly. Set `acknowledge_destructive = true` in config or pass `--acknowledge-destructive` (and confirm the disk is correct).

**`Type '/dev/sda' exactly to confirm`**
Interactive installs require typing the exact target device path to prevent accidental wipes.

**Passphrase LUKS requires manual mode**
`bootc install to-disk` only offers TPM2-bound LUKS (`--block-setup tpm2-luks`). For a passphrase LUKS2 root, debknife switches to manual partitioning and passes `--karg=rd.luks.uuid=UUID=<luks-uuid>`. Verify that the target bootc image's initramfs includes `cryptsetup` and `systemd-cryptsetup` support for unlocking LUKS at boot.

## Post-install / first boot

**No login possible**
Check `Config.ready()`: you need `root_ssh_keys` or a `username` with `user_ssh_keys`/`user_password` (or `user_password_hash`). Remember that in the TUI the key field configures **root** SSH keys; per-user `user_ssh_keys` and `user_groups` are TOML-only. Password-only users do not get `/home/<user>` created during install (only writing `.ssh/authorized_keys` creates the home directory).

**`bootc install mount` fails**
debknife injects `/etc`, users, and SSH keys via host-side `bootc install mount --sysroot <target> --latest <mnt>` before `bootc install finalize`. Ensure the `bootc` package from Gems is installed in the live environment (debknife's Debian package depends on Gems' `bootc`).

**Install log / debugging**
Run with `--log-file /live/debknife-install.log`, or press **Shell** in the summary screen to inspect `lsblk`, `findmnt`, `podman images`, and journal logs from the live environment.
