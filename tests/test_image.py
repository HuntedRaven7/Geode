from __future__ import annotations

import json

import pytest

from conftest import ScriptedRunner
from debknife.image import (
    COMPOSEFS_MARKER,
    OSTREE_MARKERS,
    ImageCheckError,
    auth_args,
    detect_backend_from_layers,
    expected_oci_arch,
    inspect_image,
    inspect_local_image,
    markers_from_probe_output,
    parse_image_ref,
)


@pytest.mark.parametrize(
    "raw,registry,repo,tag,digest",
    [
        (
            "ghcr.io/projectbluefin/dakota:stable",
            "ghcr.io",
            "projectbluefin/dakota",
            "stable",
            None,
        ),
        ("quay.io/org/os@sha256:" + "f" * 64, "quay.io", "org/os", None, "sha256:" + "f" * 64),
        ("debian:trixie", "docker.io", "library/debian", "trixie", None),
        ("ubuntu", "docker.io", "library/ubuntu", "latest", None),
        ("localhost:5000/myos:v1", "localhost:5000", "myos", "v1", None),
        (
            "docker://registry.example.com/team/img:1.2",
            "registry.example.com",
            "team/img",
            "1.2",
            None,
        ),
    ],
)
def test_parse_image_ref(raw, registry, repo, tag, digest):
    ref = parse_image_ref(raw)
    assert (ref.registry, ref.repository, ref.tag, ref.digest) == (registry, repo, tag, digest)
    assert ref.canonical.startswith(f"{registry}/{repo}")


@pytest.mark.parametrize(
    "bad",
    [
        "",
        "   ",
        "-v /dev:/dev",
        "ghcr.io/org/img;rm -rf /",
        "ghcr.io/org/img\nreboot",
        "img with space",
        "registry/img@sha256:short",
        "registry/img:bad tag",
        "registry/img:",
    ],
)
def test_parse_image_ref_rejects_bad_input(bad):
    with pytest.raises(ImageCheckError):
        parse_image_ref(bad)


def test_non_docker_transport():
    ref = parse_image_ref("oci:/tmp/image:tag")
    assert ref.transport == "oci"
    assert ref.skopeo_ref == "oci:/tmp/image:tag"


def test_expected_oci_arch():
    assert expected_oci_arch("x86_64") == "amd64"
    assert expected_oci_arch("aarch64") == "arm64"
    with pytest.raises(ImageCheckError):
        expected_oci_arch("sparc64")


def test_auth_args():
    assert auth_args(None) == []
    assert auth_args("/run/secrets/auth.json") == ["--authfile", "/run/secrets/auth.json"]


def test_detect_backend_composefs():
    markers = detect_backend_from_layers(
        [
            {"/usr/bin/bootc", "/usr/lib/modules/6.1/vmlinuz"},
            {COMPOSEFS_MARKER, "/usr/lib/bootc/6.1.0-uki.efi"},
        ]
    )
    assert markers.backend == "composefs"
    assert markers.has_bootc_binary
    assert markers.has_uki


def test_detect_backend_ostree():
    markers = detect_backend_from_layers([{"/usr/bin/bootc", OSTREE_MARKERS[0]}])
    assert markers.backend == "ostree"
    assert markers.has_ostree_prepare_root


def test_detect_backend_unknown_and_whiteouts():
    # Upper layer removes the composefs marker via OCI whiteout.
    markers = detect_backend_from_layers(
        [
            {"/usr/bin/bootc", COMPOSEFS_MARKER},
            {"/usr/lib/composefs/.wh.setup-root-conf.toml"},
        ]
    )
    assert markers.backend == "unknown"


def test_markers_from_probe_output():
    markers = markers_from_probe_output("/usr/bin/bootc\n/usr/lib/composefs/setup-root-conf.toml\n")
    assert markers.has_bootc_binary and markers.has_composefs_marker
    assert markers.backend == "composefs"


def test_inspect_image_success(scripted_runner, inspect_response):
    runner = ScriptedRunner(
        {
            ("skopeo", "inspect"): (0, json.dumps(inspect_response), ""),
            ("podman", "pull"): (0, "pulled", ""),
            ("podman", "run"): (0, "/usr/bin/bootc\n" + COMPOSEFS_MARKER + "\n", ""),
        }
    )
    assert isinstance(runner, scripted_runner)
    inspection = inspect_image(runner, "ghcr.io/projectbluefin/dakota:stable")
    assert inspection.ref.canonical == "ghcr.io/projectbluefin/dakota:stable"
    assert inspection.backend == "composefs"
    assert inspection.digest == "sha256:" + "b" * 64
    assert inspection.architecture == "amd64"
    assert runner.history[0][:4] == ("skopeo", "inspect", "--override-arch", "amd64")


def test_inspect_image_arch_mismatch(scripted_runner, inspect_response):
    inspect_response["Architecture"] = "arm64"
    runner = ScriptedRunner({("skopeo", "inspect"): (0, json.dumps(inspect_response), "")})
    with pytest.raises(ImageCheckError, match="architecture"):
        inspect_image(runner, "ghcr.io/org/os:stable", probe=False)


def test_inspect_image_missing_bootc(scripted_runner, inspect_response):
    runner = ScriptedRunner(
        {
            ("skopeo", "inspect"): (0, json.dumps(inspect_response), ""),
            ("podman", "pull"): (0, "ok", ""),
            ("podman", "run"): (0, COMPOSEFS_MARKER + "\n", ""),
        }
    )
    with pytest.raises(ImageCheckError, match="bootc"):
        inspect_image(runner, "ghcr.io/org/not-an-os:latest")


def test_inspect_local_image_success(scripted_runner):
    output = json.dumps(
        [
            {
                "Architecture": "amd64",
                "Os": "linux",
                "Id": "sha256:" + "c" * 64,
                "Config": {"Labels": {"org.opencontainers.image.title": "cached"}},
            }
        ]
    )
    runner = ScriptedRunner({("podman", "image", "inspect"): (0, output, "")})
    inspection = inspect_local_image(runner, "ghcr.io/projectbluefin/dakota:stable")
    assert inspection.architecture == "amd64"
    assert inspection.labels["org.opencontainers.image.title"] == "cached"
    assert inspection.warnings


def test_inspect_local_image_missing_or_arch_mismatch(scripted_runner):
    runner = ScriptedRunner({("podman", "image", "inspect"): (1, "", "no such image")})
    with pytest.raises(ImageCheckError, match="not cached locally"):
        inspect_local_image(runner, "ghcr.io/projectbluefin/dakota:stable")
    output = json.dumps([{"Architecture": "arm64", "Os": "linux"}])
    runner = ScriptedRunner({("podman", "image", "inspect"): (0, output, "")})
    with pytest.raises(ImageCheckError, match="architecture"):
        inspect_local_image(runner, "ghcr.io/projectbluefin/dakota:stable")


def test_inspect_image_registry_failure(scripted_runner):
    runner = ScriptedRunner({("skopeo", "inspect"): (1, "", "manifest unknown")})
    with pytest.raises(ImageCheckError, match="manifest unknown"):
        inspect_image(runner, "ghcr.io/org/missing:latest", probe=False)
