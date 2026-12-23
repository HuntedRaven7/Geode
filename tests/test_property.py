"""Hypothesis property-based tests for config, refs, plans, and filesystem safety."""

from __future__ import annotations

import contextlib
import tempfile
from pathlib import Path

import pytest
from hypothesis import HealthCheck, given, settings
from hypothesis import strategies as st

from conftest import VALID_KEY
from debknife.commands import build_plan
from debknife.config import Config, is_safe_etc_path
from debknife.disks import DiskError, build_layout, validate_device
from debknife.image import (
    COMPOSEFS_MARKER,
    OSTREE_MARKERS,
    ImageCheckError,
    ImageRef,
    detect_backend_from_layers,
    parse_image_ref,
)
from debknife.installer import (
    apply_machine_files,
    build_machine_files,
    merge_group_content,
    resolve_argv,
)

pytestmark = pytest.mark.property

SAFE_HOSTNAME = st.text(alphabet="abcdefghijklmnopqrstuvwxyz0123456789-", min_size=1, max_size=30)
SAFE_PATH_COMPONENT = st.text(alphabet="abcdefghij0123456789_.-", min_size=1, max_size=20).filter(
    lambda s: s not in (".", "..") and not s.startswith("/")
)
FULL_REF = st.builds(
    lambda reg, repo, tag: f"{reg}/{repo}:{tag}",
    st.sampled_from(["ghcr.io", "quay.io", "docker.io", "localhost:5000"]),
    st.text(alphabet="abcdefghijklmnopqrstuvwxyz0123456789_-/", min_size=1, max_size=30).filter(
        lambda s: not s.startswith("/") and not s.endswith("/") and "//" not in s
    ),
    st.text(alphabet="abcdefghijklmnopqrstuvwxyz0123456789_.-", min_size=1, max_size=20).map(
        lambda s: "v" + s
    ),
)


@settings(max_examples=120, suppress_health_check=[HealthCheck.too_slow])
@given(
    hostname=st.text(max_size=80),
    locale=st.text(max_size=40),
    timezone=st.text(max_size=40),
    keymap=st.text(max_size=20),
    username=st.text(max_size=30),
    kargs=st.lists(st.text(max_size=30), max_size=5),
    password=st.text(max_size=30),
)
def test_config_validate_and_redaction_never_crash(
    hostname, locale, timezone, keymap, username, kargs, password
):
    cfg = Config(
        hostname=hostname,
        locale=locale,
        timezone=timezone,
        keymap=keymap,
        username=username or None,
        kargs=kargs,
        user_password=password,
        luks_passphrase=password,
    )
    errors = cfg.validate()
    assert isinstance(errors, list)
    assert all(isinstance(e, str) for e in errors)
    redacted = cfg.redacted_dict()
    if password:
        assert redacted["user_password"] == "***"
        assert redacted["luks_passphrase"] == "***"
    assert isinstance(cfg.ready(), list)


@settings(max_examples=150)
@given(raw=st.text(max_size=90))
def test_parse_image_ref_is_safe_or_rejected(raw):
    try:
        ref = parse_image_ref(raw)
    except ImageCheckError:
        return
    assert isinstance(ref, ImageRef)
    for field in (
        ref.raw,
        ref.canonical,
        ref.name,
        ref.registry,
        ref.repository,
        ref.tag or "",
        ref.digest or "",
    ):
        assert "\x00" not in field
        assert "\n" not in field and "\r" not in field
        assert not any(c in field for c in ";|&$`")
    assert not ref.canonical.startswith("-")


@settings(max_examples=100)
@given(ref=FULL_REF)
def test_full_ref_normalization_idempotent(ref):
    parsed = parse_image_ref(ref)
    assert parse_image_ref(parsed.canonical).canonical == parsed.canonical


@settings(max_examples=100, suppress_health_check=[HealthCheck.too_slow])
@given(
    hostname=SAFE_HOSTNAME,
    filesystem=st.sampled_from([None, "ext4", "xfs", "btrfs"]),
    mode=st.sampled_from(["guided", "manual"]),
    encryption=st.sampled_from([None, "luks", "tpm2-luks"]),
    kargs=st.lists(st.sampled_from(["nosmt", "console=ttyS0,115200", "quiet"]), max_size=3),
    passphrase=st.text(alphabet="abcdefghij0123456789", min_size=8, max_size=24).map(
        lambda s: "s3cr3t-" + s
    ),
)
def test_plan_never_leaks_secrets_or_unresolved_placeholders(
    hostname, filesystem, mode, encryption, kargs, passphrase
):
    cfg = Config(
        image="ghcr.io/projectbluefin/dakota:stable",
        disk="/dev/sda",
        hostname=hostname,
        filesystem=filesystem,
        install_mode=mode,
        encryption=encryption,
        luks_passphrase=passphrase if encryption == "luks" else None,
        kargs=kargs,
        root_ssh_keys=[VALID_KEY],
        user_password="topsecret-password",
    )
    plan = build_plan(cfg, uefi=True)
    assert plan.steps
    assert plan.steps[0].name == "pull"
    assert any(s.name == "bootc-install" for s in plan.steps)
    context = {
        "STAGING_DIR": "/tmp/stage",
        "ROOT_DEV": "/dev/sda3",
        "ROOT_UUID": "11111111-1111-1111-1111-111111111111",
        "BOOT_UUID": "22222222-2222-2222-2222-222222222222",
        "ESP_UUID": "33333333-3333-3333-3333-333333333333",
        "LUKS_UUID": "44444444-4444-4444-4444-444444444444",
    }
    for step in plan.steps:
        assert step.argv
        assert all(isinstance(arg, str) and "\x00" not in arg for arg in step.argv)
        argv = resolve_argv(step.argv, context)
        joined = " ".join(argv) + (step.stdin or "")
        assert "topsecret-password" not in joined
        if encryption != "luks":
            assert passphrase not in joined


@settings(max_examples=100)
@given(
    disk=st.sampled_from(["/dev/sda", "/dev/nvme0n1", "/dev/vda", "/dev/mmcblk0"]),
    uefi=st.booleans(),
    separate_boot=st.booleans(),
    home=st.booleans(),
)
def test_layout_partition_numbers_and_script(disk, uefi, separate_boot, home):
    layout = build_layout(disk, uefi=uefi, separate_boot=separate_boot, home=home)
    numbers = [p.number for p in layout.partitions]
    assert numbers == list(range(1, len(numbers) + 1))
    assert len(layout.sfdisk_script.strip().splitlines()) == len(numbers) + 1
    for part in layout.partitions:
        assert layout.raw_device_for(part.name).startswith(disk)


@settings(max_examples=100)
@given(disk=st.text(max_size=60))
def test_validate_device_never_crashes(disk):
    with contextlib.suppress(DiskError):
        assert validate_device(disk).startswith("/dev/")


@settings(max_examples=100)
@given(
    layer=st.lists(
        st.sampled_from(
            [COMPOSEFS_MARKER, *OSTREE_MARKERS, "/usr/bin/bootc", "/usr/lib/bootc/x.efi"]
        ),
        max_size=8,
    )
)
def test_backend_detection_invariants(layer):
    markers = detect_backend_from_layers([set(layer)])
    assert markers.backend in ("composefs", "ostree", "unknown")
    if markers.has_uki:
        assert markers.backend == "composefs"
    elif markers.has_ostree_prepare_root:
        assert markers.backend == "ostree"


@settings(max_examples=100)
@given(parts=st.lists(SAFE_PATH_COMPONENT, min_size=1, max_size=4))
def test_extra_etc_files_stay_under_root(parts):
    rel = "/".join(parts)
    assert is_safe_etc_path(rel)
    cfg = Config(extra_etc_files={rel: "data\n"})
    files = build_machine_files(cfg)
    with tempfile.TemporaryDirectory(prefix="debknife-pbt-") as tmp:
        root = Path(tmp)
        apply_machine_files(root, files)
        target = (root / "etc" / rel).resolve()
        assert target.is_relative_to(root.resolve())
        assert target.read_text() == "data\n"


@settings(max_examples=100)
@given(
    groups=st.lists(st.sampled_from(["sudo", "wheel", "adm", "docker"]), max_size=4),
    seed_groups=st.lists(st.sampled_from(["root", "sudo", "wheel"]), max_size=3),
)
def test_group_merge_preserves_existing_and_is_idempotent(groups, seed_groups):
    seed = "".join(f"{g}:x:{1000 + i}:\n" for i, g in enumerate(dict.fromkeys(seed_groups)))
    once = merge_group_content(seed, "alice", groups)
    assert merge_group_content(once, "alice", groups) == once
    for g in dict.fromkeys(seed_groups):
        assert any(line.startswith(f"{g}:") for line in once.splitlines())
