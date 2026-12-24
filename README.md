# Geode

An archinstall-style terminal installer for **bootc composefs** systems, built on Debian 13 and modeled after [butterknife](https://justaguy.dev/drew/butterknife). Written in Go with a Bubble Tea TUI and shipped as a single static binary.

Boot a Debian 13 live ISO, pick a disk, optionally enter any bootc-compatible container reference (Debian, Fedora/Bluefin/Dakota, Arch/blueprint, …), and reboot into the installed image. Geode checks the image before installing it, lets bootc choose the storage backend (composefs or ostree) based on the image, and injects machine-local `/etc` configuration before first boot.

```
insert container: ghcr.io/projectbluefin/dakota:stable
```

## How it works

1. **Config** — `/etc/geode/config.toml` is baked into the ISO; `/live/geode/config.toml` overrides it on booted media. If `image` is defined there, the image prompt is skipped and that image is used directly. If `image` is unset, the TUI shows `insert container: `.
2. **Image check** — `skopeo inspect` (with `--override-arch`/`--override-os`), then `podman pull` and a read-only filesystem probe for `/usr/bin/bootc`, UKIs, `/usr/lib/composefs/setup-root-conf.toml`, and ostree `prepare-root.conf`. The TUI displays the detected backend and digest. Architecture/OS mismatches and non-bootc images fail early with an actionable message.
3. **Hybrid install path** (because `bootc install` must run inside the target container image):
   - *Guided* → `podman run --privileged … <image> bootc install to-disk --wipe`, letting the image choose filesystem/backend (ext4 is created with `-O verity` when needed).
   - *Manual / passphrase LUKS* → Geode creates GPT/DPS partitions with a boot-stack-aware layout (2 GiB ESP for systemd-boot/UKI composefs images, ext4 `/boot` for GRUB2/XFS or LUKS, DPS-typed root), formats root (`ext4 -O verity`, XFS, BTRFS), sets up LUKS2, mounts everything, and calls `bootc install to-filesystem` with `--root-mount-spec` and `root=`/`rd.luks.uuid=` kernel args.
   - *Offline* → with `offline = true` (or `--offline`), Geode validates a locally cached image (`podman image inspect`) or imports an `oci:`/`dir:`/`oci-archive:` image baked into the ISO via `skopeo copy`, with no network access.
4. **Machine-local config** — `bootc install mount --sysroot … --latest` exposes the installed deployment's writable `/etc` and `/var` (the composefs-native `state/deploy/<HASH>` view, not ghost `$TARGET/etc`); Geode writes hostname, locale, timezone, keymap, user account, groups, SSH keys, live-session NetworkManager profiles (`copy_network_profiles = true`), and any extra files, then runs `bootc install finalize`. OS rollback is handled by bootc deployments (no Timeshift/grub-btrfs on the read-only root).

## Safety

- Geode refuses to overwrite any disk backing `/`, `/boot`, `/boot/efi`, the running live media, or the kernel `root=`/`live-media=` device. This guard cannot be disabled.
- Interactive installs require typing the exact disk name before wiping, and show a live log of every command as it runs.
- Unattended installs require both `--unattended` (or `auto_install = true`) and `acknowledge_destructive = true` (or `--acknowledge-destructive`).

See [Quick start](docs/quickstart.md), [Image compatibility](docs/image-compatibility.md), and [Troubleshooting](docs/troubleshooting.md).

## Config reference

See [`iso/templates/config.toml.example`](iso/templates/config.toml.example). Keys: `image`, `auto_install`, `acknowledge_destructive`, `offline`, `copy_network_profiles`, `reboot`, `install_mode`, `disk`, `filesystem`, `encryption`, `luks_passphrase`, `bootloader`, `hostname`, `locale`, `timezone`, `keymap`, `username`, `user_password`, `user_password_hash`, `user_ssh_keys`, `user_groups`, `root_ssh_keys`, `pull_secret`, `wifi_ssid`, `wifi_password`, `kargs`, `target_imgref`, `allow_unknown_image`, `extra_etc_files`.

Unattended installs are triggered explicitly with `--unattended` (or `auto_install = true` in config), never implicitly, and require `acknowledge_destructive = true`.

## User creation & credentials

Geode requires **either** `root_ssh_keys` **or** a `username` plus `user_ssh_keys`/`user_password` (or `user_password_hash`) before an install is allowed. Root SSH keys are handed to bootc via `--root-ssh-authorized-keys`, which installs a tmpfiles rule so they are present on every boot even if `/root` is a tmpfs.

A non-root user is optional. When `username` is set, Geode appends entries to the installed deployment's `/etc/passwd`, `/etc/shadow`, and `/etc/group` (via `bootc install mount --sysroot … --latest` before `bootc install finalize`):

- UID starting at 1000 (skipping UIDs already in `/etc/passwd`), primary group = UID, home `/home/<username>`, shell `/bin/bash`.
- Added to `user_groups` (default `["sudo", "wheel"]`); missing groups are created with the next free GID.
- Password is hashed with `openssl passwd -6 -stdin` at install time, or supplied pre-hashed as `user_password_hash` (useful for unattended preseeds).
- If `user_ssh_keys` is set, `home/<user>/.ssh/authorized_keys` (0600) and `home/<user>/.ssh` (0700) are written.

**Current limitations (intentional for now):**
- `user_ssh_keys` and `user_groups` are **TOML-only**; the TUI's "User & keys" screen provides `Username`, `User password`, and **root** SSH public keys (not per-user keys or group selection).
- If a user is created with only a password (no `user_ssh_keys`), `/home/<username>` is **not** created during installation — only writing `.ssh/authorized_keys` creates the home directory today. There is no `/etc/skel` population, `useradd`/`chroot`, custom UID/GECOS/shell, or password-aging/expiry configuration.

```sh
geode --config /live/geode/config.toml --unattended
geode --print-plan --image ghcr.io/projectbluefin/dakota:stable --disk /dev/sda
geode --dry-run --config my-config.toml
```

## Building the live ISO

The ISO is Debian 13 `trixie` amd64 and installs `geode`, `bootc`, `bootupd`, and the `composefs` backport from the signed [Gems APT repo](https://github.com/HuntedRaven7/Gems) (`https://quinn.tarxz.zip/gems`, `stable` suite). This repo also keeps `debian/` packaging for Gems; use `GEODE_LOCAL_DEB=1` (or a path to a `.deb`) to test an unpublished build.

```sh
sudo ./iso/build.sh                                  # no pinned image -> TUI prompts
sudo GEODE_IMAGE=ghcr.io/projectbluefin/dakota:stable ./iso/build.sh
sudo GEODE_CONFIG=/path/to/preseed.toml ./iso/build.sh
sudo GEODE_LOCAL_DEB=1 ./iso/build.sh              # local package instead of Gems
```

Upstream tool pins in `iso/versions.env` and Go/GitHub Actions dependencies are tracked by [Renovate](renovate.json5). Version tags trigger `.github/workflows/release.yml`, which builds/publishes the `.deb`, live ISO, and `SHA256SUMS` as a GitHub Release.

## Development & testing

```sh
go test -race -count=1 ./...
go vet ./...
go test -tags=integration -count=1 ./internal/image   # needs skopeo
```

Test layers:

| Layer | Location | What it covers |
| --- | --- | --- |
| Unit | `internal/*/*_test.go` | config parsing/validation, ref parsing, backend detection, DPS layouts, command-plan generation, `/etc` injection, runner redaction, TUI model |
| Property-based (`pgregory.net/rapid`) | `internal/plan/property_test.go` | injection safety, secret redaction in argv, path-traversal safety, ref-parsing invariants |
| End-to-end | `internal/cli/e2e_test.go`, `tests/e2e/faketool` | full CLI flows, injected deployment files, safety guards, and fault injection against a fake external toolchain (`skopeo`, `podman`, `sfdisk`, `bootc`, …), plus ISO recipe checks |
| Integration | `internal/image/integration_test.go` | real `skopeo` against an in-process OCI registry (`-tags=integration`) |
| Real VM (manual/CI opt-in) | `tests/e2e/vm_test.sh` | QEMU/KVM unattended install from a built ISO + first-boot SSH verification (`vm-e2e` label or `workflow_dispatch`) |

Unit, property, e2e, and integration tests touch no real disks or external registries; only the opt-in VM test uses a scratch qcow2 disk. Debian 13 provides Go 1.24; `go.mod` targets `go 1.24.0` and builds with `CGO_ENABLED=0` for a static binary.

## License

Apache-2.0 — see [LICENSE](LICENSE).
