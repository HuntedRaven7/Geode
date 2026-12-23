#!/usr/bin/env bash
# Build a Debian 13 live ISO with debknife and bootc from the Gems APT repo.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ISO_DIR="$ROOT/iso"
BUILD_DIR="$ISO_DIR/build"
# live-build always reads <cwd>/config, so build config lives inside BUILD_DIR.
CONFIG_DIR="$BUILD_DIR/config"
# shellcheck source=versions.env
source "$ISO_DIR/versions.env"

DEBKNIFE_IMAGE="${DEBKNIFE_IMAGE:-}"
DEBKNIFE_CONFIG="${DEBKNIFE_CONFIG:-}"
# Optional local OCI layout directory to bake into the ISO for offline installs.
DEBKNIFE_OFFLINE_IMAGE="${DEBKNIFE_OFFLINE_IMAGE:-}"
# By default install debknife from Gems. Set DEBKNIFE_LOCAL_DEB=1 to build the
# .deb from this checkout, or point it at an existing .deb for local testing.
DEBKNIFE_LOCAL_DEB="${DEBKNIFE_LOCAL_DEB:-}"

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "missing required build tool: $1" >&2; exit 1; }
}

main() {
  [[ $EUID -eq 0 ]] || { echo "iso/build.sh must run as root (live-build needs root)" >&2; exit 1; }
  for tool in lb debootstrap gpg curl python3 sed sha256sum; do
    need "$tool"
  done

  local packages=(
    debknife bootc bootupd podman skopeo python3-urwid openssl ca-certificates
    cryptsetup-bin util-linux systemd network-manager sudo openssh-client gpg curl
  )

  echo "==> Configuring live-build ($DEBIAN_SUITE, amd64, Gems: $GEMS_REPO_URL)"
  rm -rf "$BUILD_DIR"
  mkdir -p "$BUILD_DIR/artifacts"
  mkdir -p "$CONFIG_DIR/archives" \
           "$CONFIG_DIR/package-lists" \
           "$CONFIG_DIR/includes.chroot/etc/debknife" \
           "$CONFIG_DIR/includes.chroot/root" \
           "$CONFIG_DIR/includes.chroot/etc/systemd/system/getty@tty1.service.d"

  # Gems APT source + armored signing key must be in config/archives so live-build
  # installs them in the chroot BEFORE resolving package lists.
  sed "s|@GEMS_REPO_URL@|$GEMS_REPO_URL|g; s|@GEMS_SUITE@|$GEMS_SUITE|g" \
    "$ISO_DIR/templates/gems.list.chroot" \
    > "$CONFIG_DIR/archives/gems.list.chroot"
  cp "$CONFIG_DIR/archives/gems.list.chroot" "$CONFIG_DIR/archives/gems.list.binary"
  curl -fsSL "$GEMS_REPO_URL/repo.gpg" -o "$CONFIG_DIR/archives/gems.key.chroot"
  cp "$CONFIG_DIR/archives/gems.key.chroot" "$CONFIG_DIR/archives/gems.key.binary"

  # Debian 13 uses trixie-security; live-build's generated "trixie/updates"
  # security entry is stale, so disable auto-security and provide our own.
  printf 'deb http://deb.debian.org/debian-security %s-security main\n' "$DEBIAN_SUITE" \
    > "$CONFIG_DIR/archives/debian-security.list.chroot"
  cp "$CONFIG_DIR/archives/debian-security.list.chroot" \
    "$CONFIG_DIR/archives/debian-security.list.binary"

  # The minimal debootstrap chroot has no CA bundle when apt first refreshes
  # Gems; skip TLS peer verification for that host only via --apt-options
  # (live-build 5.x ignores config/apt/apt.conf). Repo GPG signature is still
  # verified with the armored key in config/archives.

  cp "$ISO_DIR/templates/config.toml.example" \
    "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml.example"

  if [[ -n "$DEBKNIFE_OFFLINE_IMAGE" ]]; then
    [[ -d "$DEBKNIFE_OFFLINE_IMAGE" ]] || {
      echo "offline OCI image directory not found: $DEBKNIFE_OFFLINE_IMAGE" >&2; exit 1;
    }
    echo "==> Baking offline OCI image from $DEBKNIFE_OFFLINE_IMAGE"
    mkdir -p "$CONFIG_DIR/includes.chroot/opt/debknife/image"
    cp -a "$DEBKNIFE_OFFLINE_IMAGE/." "$CONFIG_DIR/includes.chroot/opt/debknife/image/"
    printf 'image = "oci:/opt/debknife/image:latest"\noffline = true\n' \
      > "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  elif [[ -n "$DEBKNIFE_CONFIG" ]]; then
    cp "$DEBKNIFE_CONFIG" "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  elif [[ -n "$DEBKNIFE_IMAGE" ]]; then
    printf 'image = "%s"\n' "$DEBKNIFE_IMAGE" \
      > "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  else
    # No image pinned: first boot shows "insert container: " in the TUI.
    printf '# No image pinned; debknife will prompt for a container reference.\n' \
      > "$CONFIG_DIR/includes.chroot/etc/debknife/config.toml"
  fi

  cp "$ISO_DIR/templates/debknife-autostart.bashrc" "$CONFIG_DIR/includes.chroot/root/.bashrc"
  cp "$ISO_DIR/templates/override.conf" \
    "$CONFIG_DIR/includes.chroot/etc/systemd/system/getty@tty1.service.d/override.conf"

  if [[ -n "$DEBKNIFE_LOCAL_DEB" ]]; then
    packages=("${packages[@]/debknife}")
    mkdir -p "$CONFIG_DIR/packages.chroot"
    if [[ "$DEBKNIFE_LOCAL_DEB" == "1" ]]; then
      need dpkg-buildpackage
      echo "==> Building local debknife Debian package"
      (cd "$ROOT" && dpkg-buildpackage -us -uc -b -d)
      cp "$ROOT"/../debknife_*.deb "$BUILD_DIR/artifacts/"
      cp "$BUILD_DIR/artifacts"/debknife_*.deb "$CONFIG_DIR/packages.chroot/"
    else
      [[ -f "$DEBKNIFE_LOCAL_DEB" ]] || { echo "missing .deb: $DEBKNIFE_LOCAL_DEB" >&2; exit 1; }
      cp "$DEBKNIFE_LOCAL_DEB" "$CONFIG_DIR/packages.chroot/"
    fi
  else
    echo "==> Using debknife from Gems ($GEMS_REPO_URL $GEMS_SUITE)"
  fi

  printf '%s\n' "${packages[@]}" > "$CONFIG_DIR/package-lists/debknife.list.chroot"

  (
    cd "$BUILD_DIR"
    lb config \
      --mode debian \
      --distribution "$DEBIAN_SUITE" \
      --architectures amd64 \
      --binary-images iso-hybrid \
      --initsystem systemd \
      --security false \
      --firmware-chroot false \
      --firmware-binary false \
      --apt-options '--yes -o Acquire::https::quinn.tarxz.zip::Verify-Peer=false' \
      --bootappend-live "boot=live components quiet"
    echo "==> Running lb build"
    lb build
  )

  local iso="$BUILD_DIR/live-image-amd64.hybrid.iso"
  [[ -f "$iso" ]] || { echo "live-build did not produce $iso" >&2; exit 1; }
  local suffix=""
  [[ -n "$DEBKNIFE_IMAGE" ]] && suffix="-${DEBKNIFE_IMAGE##*/}"
  local out="$BUILD_DIR/debknife${suffix}-${DEBIAN_SUITE}.iso"
  mv "$iso" "$out"
  sha256sum "$out" > "$out.sha256"
  echo "==> Built $out (bootc >= $BOOTC_VERSION, bootupd >= $BOOTUPD_VERSION)"
  echo "    Pin an image with: DEBKNIFE_IMAGE=ghcr.io/projectbluefin/dakota:stable ./iso/build.sh"
  echo "    Use a local deb with: DEBKNIFE_LOCAL_DEB=1 ./iso/build.sh"
}

main "$@"
