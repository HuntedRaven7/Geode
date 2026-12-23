#!/usr/bin/env bash
# Build a Debian 13 live ISO with geode and bootc from the Gems APT repo.
#
# live-build 7.x from Debian 13 is required; on other hosts the build runs in a
# privileged debian:trixie container via podman so apt/syslinux/debootstrap
# match the target release exactly.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ISO_DIR="$ROOT/iso"
BUILD_DIR="$ISO_DIR/build"
# shellcheck source=versions.env
source "$ISO_DIR/versions.env"

GEODE_IMAGE="${GEODE_IMAGE:-}"
GEODE_CONFIG="${GEODE_CONFIG:-}"
# Optional local OCI layout directory to bake into the ISO for offline installs.
GEODE_OFFLINE_IMAGE="${GEODE_OFFLINE_IMAGE:-}"
# By default install geode from Gems. Set GEODE_LOCAL_DEB=1 to build the
# .deb from this checkout, or point it at an existing .deb for local testing.
GEODE_LOCAL_DEB="${GEODE_LOCAL_DEB:-}"

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "missing required build tool: $1" >&2; exit 1; }
}

run_in_container() {
  need podman
  mkdir -p "$BUILD_DIR/inputs"
  local args=(
    --rm --privileged
    -v "$ROOT:/work" -w /work
    -e GEODE_IN_CONTAINER=1
    -e "GEODE_IMAGE=$GEODE_IMAGE"
  )
  if [[ -n "$GEODE_CONFIG" ]]; then
    cp "$GEODE_CONFIG" "$BUILD_DIR/inputs/config.toml"
    args+=(-e GEODE_CONFIG=/work/iso/build/inputs/config.toml)
  fi
  if [[ -n "$GEODE_OFFLINE_IMAGE" ]]; then
    [[ -d "$GEODE_OFFLINE_IMAGE" ]] || {
      echo "offline OCI image directory not found: $GEODE_OFFLINE_IMAGE" >&2; exit 1;
    }
    rm -rf "$BUILD_DIR/inputs/oci-image"
    mkdir -p "$BUILD_DIR/inputs/oci-image"
    cp -a "$GEODE_OFFLINE_IMAGE/." "$BUILD_DIR/inputs/oci-image/"
    args+=(-e GEODE_OFFLINE_IMAGE=/work/iso/build/inputs/oci-image)
  fi
  if [[ -n "$GEODE_LOCAL_DEB" && "$GEODE_LOCAL_DEB" != "1" ]]; then
    [[ -f "$GEODE_LOCAL_DEB" ]] || { echo "missing .deb: $GEODE_LOCAL_DEB" >&2; exit 1; }
    cp "$GEODE_LOCAL_DEB" "$BUILD_DIR/inputs/"
    args+=(-e "GEODE_LOCAL_DEB=/work/iso/build/inputs/$(basename "$GEODE_LOCAL_DEB")")
  elif [[ "$GEODE_LOCAL_DEB" == "1" ]]; then
    args+=(-e GEODE_LOCAL_DEB=1)
  fi
  echo "==> Building ISO in privileged debian:$DEBIAN_SUITE container"
  exec podman run "${args[@]}" "debian:$DEBIAN_SUITE" ./iso/build.sh
}

main() {
  if [[ "${GEODE_IN_CONTAINER:-}" != "1" ]] && ! grep -qs '^ID=debian' /etc/os-release; then
    run_in_container
    return
  fi

  [[ $EUID -eq 0 ]] || { echo "iso/build.sh must run as root inside the build container" >&2; exit 1; }
  if [[ "${GEODE_IN_CONTAINER:-}" == "1" ]]; then
    echo "==> Installing live-build toolchain in container"
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      live-build debootstrap xorriso squashfs-tools curl gnupg python3 ca-certificates \
      dpkg-dev debhelper dh-python pybuild-plugin-pyproject python3-setuptools
  fi
  for tool in lb debootstrap gpg curl python3 sed sha256sum; do
    need "$tool"
  done

  local packages=(
    geode bootc bootupd podman skopeo python3-urwid openssl ca-certificates
    cryptsetup-bin util-linux systemd network-manager sudo openssh-client gpg curl
  )

  echo "==> Configuring live-build ($DEBIAN_SUITE, amd64, Gems: $GEMS_REPO_URL)"
  # live-build always reads <cwd>/config, so build config lives inside BUILD_DIR.
  CONFIG_DIR="$BUILD_DIR/config"
  rm -rf "$CONFIG_DIR" "$BUILD_DIR/chroot" "$BUILD_DIR/binary"
  mkdir -p "$BUILD_DIR/artifacts" \
           "$CONFIG_DIR/archives" \
           "$CONFIG_DIR/package-lists" \
           "$CONFIG_DIR/includes.chroot/etc/geode" \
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

  # Debian 13 uses trixie-security; provide an explicit security source.
  printf 'deb http://deb.debian.org/debian-security %s-security main\n' "$DEBIAN_SUITE" \
    > "$CONFIG_DIR/archives/debian-security.list.chroot"
  cp "$CONFIG_DIR/archives/debian-security.list.chroot" \
    "$CONFIG_DIR/archives/debian-security.list.binary"

  cp "$ISO_DIR/templates/config.toml.example" \
    "$CONFIG_DIR/includes.chroot/etc/geode/config.toml.example"

  if [[ -n "$GEODE_OFFLINE_IMAGE" ]]; then
    [[ -d "$GEODE_OFFLINE_IMAGE" ]] || {
      echo "offline OCI image directory not found: $GEODE_OFFLINE_IMAGE" >&2; exit 1;
    }
    echo "==> Baking offline OCI image from $GEODE_OFFLINE_IMAGE"
    mkdir -p "$CONFIG_DIR/includes.chroot/opt/geode/image"
    cp -a "$GEODE_OFFLINE_IMAGE/." "$CONFIG_DIR/includes.chroot/opt/geode/image/"
    printf 'image = "oci:/opt/geode/image:latest"\noffline = true\n' \
      > "$CONFIG_DIR/includes.chroot/etc/geode/config.toml"
  elif [[ -n "$GEODE_CONFIG" ]]; then
    cp "$GEODE_CONFIG" "$CONFIG_DIR/includes.chroot/etc/geode/config.toml"
  elif [[ -n "$GEODE_IMAGE" ]]; then
    printf 'image = "%s"\n' "$GEODE_IMAGE" \
      > "$CONFIG_DIR/includes.chroot/etc/geode/config.toml"
  else
    # No image pinned: first boot shows "insert container: " in the TUI.
    printf '# No image pinned; geode will prompt for a container reference.\n' \
      > "$CONFIG_DIR/includes.chroot/etc/geode/config.toml"
  fi

  cp "$ISO_DIR/templates/geode-autostart.bashrc" "$CONFIG_DIR/includes.chroot/root/.bashrc"
  cp "$ISO_DIR/templates/override.conf" \
    "$CONFIG_DIR/includes.chroot/etc/systemd/system/getty@tty1.service.d/override.conf"

  if [[ -n "$GEODE_LOCAL_DEB" ]]; then
    packages=("${packages[@]/geode}")
    mkdir -p "$CONFIG_DIR/packages.chroot"
    if [[ "$GEODE_LOCAL_DEB" == "1" ]]; then
      echo "==> Building local geode Debian package"
      (cd "$ROOT" && dpkg-buildpackage -us -uc -b -d)
      cp "$ROOT"/../geode_*.deb "$BUILD_DIR/artifacts/"
      cp "$BUILD_DIR/artifacts"/geode_*.deb "$CONFIG_DIR/packages.chroot/"
    else
      [[ -f "$GEODE_LOCAL_DEB" ]] || { echo "missing .deb: $GEODE_LOCAL_DEB" >&2; exit 1; }
      cp "$GEODE_LOCAL_DEB" "$CONFIG_DIR/packages.chroot/"
    fi
  else
    echo "==> Using geode from Gems ($GEMS_REPO_URL $GEMS_SUITE)"
  fi

  printf '%s\n' "${packages[@]}" > "$CONFIG_DIR/package-lists/geode.list.chroot"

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
      --debootstrap-options "--include=ca-certificates" \
      --bootappend-live "boot=live components quiet"
    echo "==> Running lb build"
    lb build
  )

  local iso="$BUILD_DIR/live-image-amd64.hybrid.iso"
  [[ -f "$iso" ]] || { echo "live-build did not produce $iso" >&2; exit 1; }
  local suffix=""
  [[ -n "$GEODE_IMAGE" ]] && suffix="-${GEODE_IMAGE##*/}"
  local out="$BUILD_DIR/geode${suffix}-${DEBIAN_SUITE}.iso"
  mv "$iso" "$out"
  sha256sum "$out" > "$out.sha256"
  echo "==> Built $out (bootc >= $BOOTC_VERSION, bootupd >= $BOOTUPD_VERSION)"
  echo "    Pin an image with: GEODE_IMAGE=ghcr.io/projectbluefin/dakota:stable ./iso/build.sh"
  echo "    Use a local deb with: GEODE_LOCAL_DEB=1 ./iso/build.sh"
}

main "$@"
