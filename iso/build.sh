#!/usr/bin/env bash
# Build a Debian 13 live ISO with debknife and bootc from the Gems APT repo.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ISO_DIR="$ROOT/iso"
BUILD_DIR="$ISO_DIR/build"
CONFIG_DIR="$ISO_DIR/config"
# shellcheck source=versions.env
source "$ISO_DIR/versions.env"

DEBKNIFE_IMAGE="${DEBKNIFE_IMAGE:-}"
DEBKNIFE_CONFIG="${DEBKNIFE_CONFIG:-}"

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "missing required build tool: $1" >&2; exit 1; }
}

main() {
  [[ $EUID -eq 0 ]] || { echo "iso/build.sh must run as root (live-build needs root)" >&2; exit 1; }
  for tool in lb debootstrap dpkg-buildpackage gpg curl python3 sed sha256sum; do
    need "$tool"
  done

  mkdir -p "$BUILD_DIR/artifacts"
  echo "==> Building debknife Debian package"
  (
    cd "$ROOT"
    dpkg-buildpackage -us -uc -b -d
    mv "$ROOT"/../debknife_*.deb "$BUILD_DIR/artifacts/"
  )

  echo "==> Configuring live-build ($DEBIAN_SUITE, amd64, Gems: $GEMS_REPO_URL)"
  rm -rf "$CONFIG_DIR" "$BUILD_DIR/chroot" "$BUILD_DIR/binary"
  mkdir -p "$CONFIG_DIR/includes.chroot/etc/apt/sources.list.d" \
           "$CONFIG_DIR/includes.chroot/etc/apt/keyrings" \
           "$CONFIG_DIR/includes.chroot/etc/debknife" \
           "$CONFIG_DIR/includes.chroot/root" \
           "$CONFIG_DIR/hooks/live"

  sed "s|@GEMS_REPO_URL@|$GEMS_REPO_URL|g; s|@GEMS_SUITE@|$GEMS_SUITE|g" \
    "$ISO_DIR/templates/gems.list.chroot" \
    > "$CONFIG_DIR/includes.chroot/etc/apt/sources.list.d/gems.list"
  sed "s|@GEMS_REPO_URL@|$GEMS_REPO_URL|g" \
    "$ISO_DIR/templates/gems-repo.env" \
    > "$CONFIG_DIR/includes.chroot/etc/debknife/gems-repo.env"

  cp "$ISO_DIR/templates/config.toml.example" \
    "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml.example"

  if [[ -n "$DEBKNIFE_CONFIG" ]]; then
    cp "$DEBKNIFE_CONFIG" "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  elif [[ -n "$DEBKNIFE_IMAGE" ]]; then
    printf 'image = "%s"\n' "$DEBKNIFE_IMAGE" \
      > "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  else
    # No image pinned: first boot shows "insert container: " in the TUI.
    printf '# No image pinned; debknife will prompt for a container reference.\n' \
      > "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  fi

  cp "$ISO_DIR/templates/debknife-autostart.bashrc" \
    "$CONFIG_DIR/includes.chroot/root/.bashrc"
  mkdir -p "$CONFIG_DIR/includes.chroot/etc/systemd/system/getty@tty1.service.d" \
           "$CONFIG_DIR/package-lists"
  cp "$ISO_DIR/templates/override.conf" \
    "$CONFIG_DIR/includes.chroot/etc/systemd/system/getty@tty1.service.d/override.conf"
  : > "$CONFIG_DIR/package-lists/none.list.chroot"
  cp "$ISO_DIR/hooks/10-gems-key.hook.chroot" "$CONFIG_DIR/hooks/live/"
  chmod +x "$CONFIG_DIR/hooks/live/10-gems-key.hook.chroot"

  lb config \
    --distribution "$DEBIAN_SUITE" \
    --architectures amd64 \
    --binary-images iso-hybrid \
    --initsystem systemd \
    --bootappend-live "boot=live components quiet" \
    --apt-source-archives false \
    --cache-packages true \
    --packages "bootc bootupd podman skopeo python3-urwid openssl cryptsetup-bin util-linux systemd NetworkManager sudo openssh-client gpg curl" \
    --package-lists "none" \
    --firmware-chroot false

  mkdir -p "$CONFIG_DIR/packages.chroot"
  cp "$BUILD_DIR/artifacts"/debknife_*.deb "$CONFIG_DIR/packages.chroot/"

  echo "==> Running lb build"
  (cd "$BUILD_DIR" && lb build)

  local iso="$BUILD_DIR/live-image-amd64.hybrid.iso"
  [[ -f "$iso" ]] || { echo "live-build did not produce $iso" >&2; exit 1; }
  local out="$BUILD_DIR/debknife-${DEBKNIFE_IMAGE##*/}-${DEBIAN_SUITE}.iso"
  mv "$iso" "$out"
  sha256sum "$out" > "$out.sha256"
  echo "==> Built $out (bootc >= $BOOTC_VERSION, bootupd >= $BOOTUPD_VERSION)"
  echo "    Override pinned image with: DEBKNIFE_IMAGE=ghcr.io/projectbluefin/dakota:stable ./iso/build.sh"
}

main "$@"
