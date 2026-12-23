# debknife 🔪

An archinstall-style terminal installer for **bootc composefs** systems, built on Debian 13 and modeled after [butterknife](https://justaguy.dev/drew/butterknife).

Boot a Debian 13 live ISO, pick a disk, optionally enter any bootc-compatible container reference, and reboot into the installed image. debknife checks the image before installing it, lets bootc choose the storage backend (composefs or ostree) based on the image, and injects machine-local `/etc` configuration before first boot.

```
insert container: ghcr.io/projectbluefin/dakota:stable
```

## How it works

1. **Config** — `/etc/debknife/config.toml` is baked into the ISO; `/live/debknife/config.toml` overrides it on booted media. If `image` is defined there, the image prompt is skipped and that image is used directly. If `image` is unset, the TUI shows `insert container: `.
2. **Image check** — `skopeo inspect` (with `--override-arch`/`--override-os`), then `podman pull` and a read-only filesystem probe for `/usr/bin/bootc`, UKIs, `/usr/lib/composefs/setup-root-conf.toml`, and ostree `prepare-root.conf`. The TUI displays the detected backend and digest. Architecture/OS mismatches and non-bootc images fail early with an actionable message.
3. **Hybrid install path** (because `bootc install` must run inside the target container image):
   - *Guided* → `podman run --privileged … <image> bootc install to-disk --wipe`, letting the image choose filesystem/backend (ext4 is created with `-O verity` when needed).
   - *Manual / passphrase LUKS* → debknife creates GPT/DPS partitions (ESP, optional `/boot`, root, optional `/home`), formats root (`ext4 -O verity`, XFS, BTRFS), sets up LUKS2, mounts everything, and calls `bootc install to-filesystem` with `--root-mount-spec` and `root=`/`rd.luks.uuid=` kernel args.
4. **Machine-local config** — `bootc install mount --sysroot … --latest` exposes the installed deployment's writable `/etc` and `/var`; debknife writes hostname, locale, timezone, keymap, user account, groups, SSH keys, and any extra files, then runs `bootc install finalize`. OS rollback is handled by bootc deployments (no Timeshift/grub-btrfs on the read-only root).

## Config reference

See [`iso/templates/config.toml.example`](iso/templates/config.toml.example). Keys: `image`, `auto_install`, `reboot`, `install_mode`, `disk`, `filesystem`, `encryption`, `luks_passphrase`, `bootloader`, `hostname`, `locale`, `timezone`, `keymap`, `username`, `user_password`, `user_password_hash`, `user_ssh_keys`, `user_groups`, `root_ssh_keys`, `pull_secret`, `wifi_ssid`, `wifi_password`, `kargs`, `target_imgref`, `allow_unknown_image`, `extra_etc_files`.

Unattended installs are triggered explicitly with `--unattended` (or `auto_install = true` in config), never implicitly.

```sh
debknife --config /live/debknife/config.toml --unattended
debknife --print-plan --image ghcr.io/projectbluefin/dakota:stable --disk /dev/sda
debknife --dry-run --config my-config.toml
```

## Building the live ISO

The ISO is Debian 13 `trixie` amd64 and gets `bootc`, `bootupd`, and the `composefs` backport from the signed [Gems APT repo](https://github.com/HuntedRaven7/Gems) (`https://quinn.tarxz.zip/gems`, `stable` suite). debknife itself is packaged in `debian/` and can be published in Gems too.

```sh
sudo ./iso/build.sh                                  # no pinned image -> TUI prompts
sudo DEBKNIFE_IMAGE=ghcr.io/projectbluefin/dakota:stable ./iso/build.sh
sudo DEBKNIFE_CONFIG=/path/to/preseed.toml ./iso/build.sh
```

Upstream tool pins in `iso/versions.env` and Python/GitHub Actions dependencies are tracked by [Renovate](renovate.json5).

## Development & testing

```sh
python3 -m venv .venv && .venv/bin/pip install -e '.[dev]'
.venv/bin/ruff check src tests
.venv/bin/pytest --cov=debknife
```

Test layers:

| Layer | Location | What it covers |
| --- | --- | --- |
| Unit | `tests/test_*.py` | config parsing/validation, ref parsing, backend detection, DPS layouts, command-plan generation, `/etc` injection |
| Property-based (Hypothesis) | `tests/test_property.py` | injection safety, secret redaction in argv, idempotence, path-traversal safety, layout invariants |
| End-to-end | `tests/e2e/` | full CLI + urwid TUI flows and injected deployment files against a fake external toolchain (`skopeo`, `podman`, `sfdisk`, `bootc`, …), plus ISO recipe checks |

No real disks or registries are touched by the test suite.

## License

Apache-2.0 — see [LICENSE](LICENSE).
