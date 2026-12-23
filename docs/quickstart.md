# Quick start

debknife ships as a Debian 13 `trixie` amd64 live ISO with `bootc`, `bootupd`, `podman`, `skopeo`, and `debknife` installed from the signed [Gems APT repo](https://github.com/HuntedRaven7/Gems). The installer itself can put any bootc-compatible image on disk (Debian, Fedora/Bluefin, Arch/blueprint, …); see [Image compatibility](image-compatibility.md).

## 1. Build or download the ISO

```sh
# Uses debknife from Gems; no image pinned (TUI prompts for a container).
sudo ./iso/build.sh

# Pin a specific image so the TUI skips the image prompt.
sudo DEBKNIFE_IMAGE=ghcr.io/projectbluefin/dakota:stable ./iso/build.sh

# Bake an offline OCI layout directory into the ISO for network-free installs.
sudo DEBKNIFE_OFFLINE_IMAGE=/path/to/oci-layout ./iso/build.sh

# Bake a full preseed config (including unattended installs).
sudo DEBKNIFE_CONFIG=/path/to/preseed.toml ./iso/build.sh
```

For ISO development against an unpublished checkout, set `DEBKNIFE_LOCAL_DEB=1` (build a local `.deb`) or `DEBKNIFE_LOCAL_DEB=/path/to/debknife_*.deb`; otherwise the ISO simply apt-installs `debknife` from Gems.

Boot the resulting `iso/build/debknife-*.iso` (BIOS or UEFI). On tty1 debknife starts automatically as root.

## 2. Interactive install

1. **(Optional) Network** — wired works automatically; connect Wi-Fi with `nmcli` on the Network screen.
2. **Disk** — pick a disk from the detected list (radio buttons fill in the device field) and choose guided or manual mode, plus optional LUKS.
3. **Image** — only shown when `image` is unset in config:
   ```
   insert container: ghcr.io/projectbluefin/dakota:stable
   ```
   debknife checks architecture/OS, pulls the image, and probes for bootc/composefs markers before continuing.
4. **Localization & User & keys** — hostname, locale, timezone, keymap, optional non-root user, root SSH public keys, and optional registry pull secret.
5. **Summary → Confirm & Install** — type the exact disk name (e.g. `/dev/sda`) to confirm the destructive wipe. Booted/live media is always refused. A live log shows each command as it runs. Remove the ISO and reboot.

## 3. Unattended install

Unattended installs require explicit opt-in (`--unattended` or `auto_install = true`) **and** `acknowledge_destructive = true` (or `--acknowledge-destructive`). The booted-media guard can never be disabled.

```toml
image = "ghcr.io/projectbluefin/dakota:stable"
disk = "/dev/sda"
auto_install = true
acknowledge_destructive = true
reboot = true
hostname = "debknife-vm"
username = "e2e"
user_password_hash = "$6$..."            # openssl passwd -6 -stdin
root_ssh_keys = ["ssh-ed25519 AAAA... user@host"]
```

```sh
debknife --config /live/debknife/config.toml --unattended
debknife --print-plan --image ghcr.io/projectbluefin/dakota:stable --disk /dev/sda
debknife --dry-run --config preseed.toml

# Offline install from an image baked into the ISO or cached in podman storage.
debknife --offline --config /etc/debknife/config.toml --unattended
```

Config precedence: `/etc/debknife/config.toml` (baked into ISO) → `/live/debknife/config.toml` (override on booted media) → `--config` files → CLI overrides.

## 4. Verify the installed system

```sh
bootc status
findmnt -no TARGET,SOURCE,FSTYPE,OPTIONS /
cat /proc/cmdline        # composefs.digest= or composefs= for composefs images
cat /sysroot/.bootc-aleph.json
```

## 5. Real VM end-to-end test

On a machine with `/dev/kvm` and root:

```sh
sudo ./tests/e2e/vm_test.sh --build --image ghcr.io/projectbluefin/dakota:stable
```

This builds an ISO with a generated preseed, boots QEMU with a scratch qcow2 disk, waits for SSH into the installed system, and runs `tests/e2e/vm_verify.sh`. In GitHub Actions the same test runs via `workflow_dispatch` (`run_vm_e2e`) or the `vm-e2e` PR label.
