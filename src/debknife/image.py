"""Container image reference parsing, registry inspection, and bootc checks."""

from __future__ import annotations

import json
import platform
import re
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .runner import CommandRunner

OCI_ARCH = {
    "x86_64": "amd64",
    "amd64": "amd64",
    "aarch64": "arm64",
    "arm64": "arm64",
    "armv7l": "arm",
    "armv6l": "arm",
    "ppc64le": "ppc64le",
    "s390x": "s390x",
    "riscv64": "riscv64",
}

TRANSPORTS = ("docker://", "oci:", "oci-archive:", "dir:", "containers-storage:", "oci-layout:")
FORBIDDEN_CHARS = set(" \t\n\r\x00;|&$`\"'<>?*[]{}~")
REF_RE = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$")
DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}$")

COMPOSEFS_MARKER = "/usr/lib/composefs/setup-root-conf.toml"
OSTREE_MARKERS = ("/usr/lib/ostree/prepare-root.conf", "/etc/ostree/prepare-root.conf")
BOOTC_BINARIES = ("/usr/bin/bootc", "/bin/bootc")


class ImageCheckError(ValueError):
    """The supplied container reference is invalid or unsuitable for bootc."""


@dataclass(frozen=True)
class ImageRef:
    """A parsed container image reference."""

    raw: str
    transport: str = "docker"
    name: str = ""
    registry: str = "docker.io"
    repository: str = ""
    tag: str | None = None
    digest: str | None = None

    @property
    def canonical(self) -> str:
        """Fully-qualified reference (without transport prefix)."""
        base = f"{self.registry}/{self.repository}"
        if self.digest:
            return f"{base}@{self.digest}"
        return f"{base}:{self.tag or 'latest'}"

    @property
    def skopeo_ref(self) -> str:
        if self.transport == "docker":
            return f"docker://{self.canonical}"
        return self.raw

    @property
    def podman_ref(self) -> str:
        return self.canonical if self.transport == "docker" else self.raw


def parse_image_ref(raw: str) -> ImageRef:
    """Parse and validate a container reference; raise ImageCheckError on bad input."""
    if not isinstance(raw, str) or not raw.strip():
        raise ImageCheckError("insert container: empty image reference")
    value = raw.strip()
    if any(c in FORBIDDEN_CHARS for c in value) or value.startswith("-"):
        raise ImageCheckError(f"invalid characters in image reference: {value!r}")

    transport = "docker"
    name = value
    for prefix in TRANSPORTS:
        if value.startswith(prefix):
            if prefix == "docker://":
                transport = "docker"
                name = value[len(prefix) :]
            else:
                transport = prefix.rstrip(":")
                name = value
            break

    if transport != "docker" or not REF_RE.fullmatch(name):
        if transport == "docker" and not REF_RE.fullmatch(name):
            raise ImageCheckError(f"invalid image reference: {value!r}")
        return ImageRef(raw=value, transport=transport, name=name)

    digest: str | None = None
    tag: str | None = None
    if "@" in name:
        name, digest = name.split("@", 1)
        if not DIGEST_RE.fullmatch(digest):
            raise ImageCheckError("digest must be sha256:<64 hex digits>")
    if ":" in name.rsplit("/", 1)[-1]:
        name, tag = name.rsplit(":", 1)
        if not re.fullmatch(r"[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}", tag):
            raise ImageCheckError(f"invalid tag: {tag!r}")
    parts = name.split("/")
    if not parts or not all(parts):
        raise ImageCheckError(f"invalid image reference: {value!r}")
    if len(parts) == 1 or ("." not in parts[0] and ":" not in parts[0] and parts[0] != "localhost"):
        registry = "docker.io"
        repository = name if len(parts) > 1 else f"library/{name}"
        if len(parts) == 1 and tag is None and digest is None:
            tag = "latest"
    else:
        registry = parts[0]
        repository = "/".join(parts[1:])
    if not repository:
        raise ImageCheckError(f"missing repository in image reference: {value!r}")
    return ImageRef(
        raw=value,
        transport=transport,
        name=name,
        registry=registry,
        repository=repository,
        tag=tag,
        digest=digest,
    )


@dataclass
class ImageMarkers:
    """Filesystem markers discovered inside the image."""

    has_uki: bool = False
    has_composefs_marker: bool = False
    has_ostree_prepare_root: bool = False
    has_bootc_binary: bool = False
    uki_files: list[str] = field(default_factory=list)

    @property
    def backend(self) -> str:
        """composefs, ostree, or unknown (bootc decides at install time)."""
        if self.has_uki or (self.has_composefs_marker and not self.has_ostree_prepare_root):
            return "composefs"
        if self.has_ostree_prepare_root:
            return "ostree"
        return "unknown"


def detect_backend_from_layers(layers: list[set[str]]) -> ImageMarkers:
    """Inspect file paths from OCI layers (base -> top) for bootc/composefs markers.

    Handles OCI whiteouts so a deleted marker in an upper layer is not reported.
    """
    markers = ImageMarkers()
    seen: set[str] = set()
    whiteouts: set[str] = set()
    opaque_dirs: set[str] = set()
    # Layers are ordered base -> top; walk top -> base so whiteouts from upper
    # layers hide files in all lower layers.
    for layer in reversed(layers):
        layer_whiteouts: set[str] = set()
        layer_opaque: set[str] = set()
        for name in layer:
            base = name.rsplit("/", 1)[-1]
            parent = name.rsplit("/", 1)[0]
            if base == ".wh..wh..opq":
                layer_opaque.add(parent)
            elif base.startswith(".wh."):
                target = base[len(".wh.") :]
                layer_whiteouts.add(f"{parent}/{target}" if parent else target)
        for path in layer:
            if path in seen:
                continue
            filename = path.rsplit("/", 1)[-1]
            if filename.startswith(".wh."):
                continue
            if any(path == w or path.startswith(w.rstrip("/") + "/") for w in whiteouts):
                continue
            if any(
                parent == "" or path.startswith(parent.rstrip("/") + "/") for parent in opaque_dirs
            ):
                continue
            seen.add(path)
            if path == COMPOSEFS_MARKER:
                markers.has_composefs_marker = True
            if path in OSTREE_MARKERS:
                markers.has_ostree_prepare_root = True
            if path in BOOTC_BINARIES:
                markers.has_bootc_binary = True
            if path.lower().endswith((".efi", ".efi.addon")) or "/ukis/" in path.lower():
                markers.has_uki = True
                markers.uki_files.append(path)
        whiteouts.update(layer_whiteouts)
        opaque_dirs.update(layer_opaque)
    return markers


def markers_from_probe_output(text: str) -> ImageMarkers:
    """Parse the fixed probe script output produced by probe_image_files()."""
    markers = ImageMarkers()
    for line in text.splitlines():
        path = line.strip()
        if not path:
            continue
        if path == COMPOSEFS_MARKER:
            markers.has_composefs_marker = True
        elif path in OSTREE_MARKERS:
            markers.has_ostree_prepare_root = True
        elif path in BOOTC_BINARIES:
            markers.has_bootc_binary = True
        else:
            markers.has_uki = True
            markers.uki_files.append(path)
    return markers


# Static, user-input-free script: no interpolation of the image reference.
PROBE_SCRIPT = (
    "for p in /usr/lib/composefs/setup-root-conf.toml /usr/lib/ostree/prepare-root.conf "
    "/etc/ostree/prepare-root.conf /usr/bin/bootc /bin/bootc; do "
    '[ -e "$p" ] && echo "$p"; done; '
    'find /usr/lib/bootc /boot /EFI -maxdepth 3 -type f -name "*.efi" 2>/dev/null | head -20'
)


def probe_image_files(runner: CommandRunner, ref: ImageRef) -> ImageMarkers | None:
    """Probe a pulled image for bootc/composefs markers without executing image code."""
    argv = [
        "podman",
        "run",
        "--rm",
        "--entrypoint=",
        ref.podman_ref,
        "/bin/sh",
        "-c",
        PROBE_SCRIPT,
    ]
    result = runner.run(argv, check=False)
    if result.returncode != 0:
        return None
    return markers_from_probe_output(result.stdout)


@dataclass
class ImageInspection:
    """Result of checking a container image before installing it."""

    ref: ImageRef
    digest: str = ""
    architecture: str = ""
    os: str = ""
    created: str = ""
    labels: dict[str, str] = field(default_factory=dict)
    markers: ImageMarkers = field(default_factory=ImageMarkers)
    warnings: list[str] = field(default_factory=list)

    @property
    def backend(self) -> str:
        return self.markers.backend


def expected_oci_arch(machine: str | None = None) -> str:
    machine = machine or platform.machine()
    if machine not in OCI_ARCH:
        raise ImageCheckError(f"unsupported host architecture: {machine}")
    return OCI_ARCH[machine]


def auth_args(pull_secret: str | Path | None) -> list[str]:
    if pull_secret is None:
        return []
    return ["--authfile", str(pull_secret)]


def tls_args(ref: ImageRef) -> list[str]:
    """Allow plain HTTP for loopback registries (common for local mirrors/CI)."""
    if ref.registry.startswith(("localhost", "127.0.0.1", "[::1]")):
        return ["--tls-verify=false"]
    return []


def inspect_image(
    runner: CommandRunner,
    raw_ref: str,
    *,
    pull_secret: str | Path | None = None,
    probe: bool = True,
    allow_unknown: bool = False,
) -> ImageInspection:
    """Verify a reference exists, matches the host arch, and contains bootc support."""
    ref = parse_image_ref(raw_ref)
    arch = expected_oci_arch()
    auth = auth_args(pull_secret)

    raw_args = [
        "skopeo",
        "inspect",
        *auth,
        *tls_args(ref),
        "--override-arch",
        arch,
        "--override-os",
        "linux",
        ref.skopeo_ref,
    ]
    result = runner.run(raw_args, check=False)
    if result.returncode != 0:
        raise ImageCheckError(
            f"cannot inspect {ref.canonical}: {result.stderr.strip() or 'not found'}"
        )
    try:
        info: dict[str, Any] = json.loads(result.stdout)
    except json.JSONDecodeError as exc:
        raise ImageCheckError(f"invalid skopeo inspect output for {ref.canonical}: {exc}") from exc

    found_arch = str(info.get("Architecture", ""))
    found_os = str(info.get("Os", ""))
    if found_os and found_os != "linux":
        raise ImageCheckError(f"image OS is {found_os!r}, expected 'linux'")
    if found_arch and found_arch != arch:
        raise ImageCheckError(f"image architecture is {found_arch!r}, host is {arch!r}")

    inspection = ImageInspection(
        ref=ref,
        digest=str(info.get("Digest", "")),
        architecture=found_arch or arch,
        os=found_os or "linux",
        created=str(info.get("Created", "")),
        labels={str(k): str(v) for k, v in (info.get("Labels") or {}).items()},
    )

    probed = False
    if probe and ref.transport == "docker":
        # Make sure the image is in local storage so install does not pull twice.
        pull = runner.run(["podman", "pull", *auth, *tls_args(ref), ref.podman_ref], check=False)
        if pull.returncode != 0:
            raise ImageCheckError(f"cannot pull {ref.canonical}: {pull.stderr.strip()}")
        markers = probe_image_files(runner, ref)
        if markers is not None:
            inspection.markers = markers
            probed = True
        else:
            inspection.warnings.append(
                "could not probe image for composefs markers; bootc will decide"
            )

    if probed and not inspection.markers.has_bootc_binary:
        raise ImageCheckError(
            f"{ref.canonical} does not contain /usr/bin/bootc; "
            "it is not a bootc-compatible OS image"
        )
    if inspection.backend == "unknown" and not allow_unknown:
        inspection.warnings.append(
            "composefs/ostree backend not detected from image; bootc will select at install time"
        )
    return inspection


def inspect_local_image(
    runner: CommandRunner, raw_ref: str, *, pull_secret: str | Path | None = None
) -> ImageInspection:
    """Validate an image already cached in podman storage (offline installs)."""
    ref = parse_image_ref(raw_ref)
    arch = expected_oci_arch()
    result = runner.run(["podman", "image", "inspect", ref.podman_ref], check=False)
    if result.returncode != 0:
        raise ImageCheckError(
            f"image {ref.canonical} is not cached locally for offline install: "
            f"{result.stderr.strip() or 'not found'}"
        )
    try:
        data = json.loads(result.stdout)
        info: dict[str, Any] = data[0] if isinstance(data, list) else data
    except (json.JSONDecodeError, IndexError, KeyError) as exc:
        raise ImageCheckError(f"invalid podman image inspect output: {exc}") from exc
    found_arch = str(info.get("Architecture", ""))
    found_os = str(info.get("Os", ""))
    if found_os and found_os != "linux":
        raise ImageCheckError(f"image OS is {found_os!r}, expected 'linux'")
    if found_arch and found_arch != arch:
        raise ImageCheckError(f"image architecture is {found_arch!r}, host is {arch!r}")
    config = info.get("Config") or {}
    return ImageInspection(
        ref=ref,
        digest=str(info.get("Id", "")),
        architecture=found_arch or arch,
        os=found_os or "linux",
        labels={str(k): str(v) for k, v in (config.get("Labels") or {}).items()},
        warnings=["offline install: bootc will determine the storage backend at install time"],
    )
