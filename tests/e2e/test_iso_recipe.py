"""End-to-end checks of the ISO build recipe, Debian packaging, and Renovate config."""

from __future__ import annotations

import subprocess
import tomllib
from pathlib import Path

import pytest

from debknife.image import parse_image_ref

pytestmark = pytest.mark.e2e

ROOT = Path(__file__).resolve().parents[2]


def test_shell_scripts_syntax():
    for script in (
        ROOT / "iso/build.sh",
        ROOT / "tests/e2e/vm_test.sh",
        ROOT / "tests/e2e/vm_verify.sh",
    ):
        result = subprocess.run(["bash", "-n", str(script)], capture_output=True, text=True)
        assert result.returncode == 0, result.stderr


def test_iso_recipe_references_debian_13_and_gems():
    build = (ROOT / "iso/build.sh").read_text()
    versions = (ROOT / "iso/versions.env").read_text()
    gems_list = (ROOT / "iso/templates/gems.list.chroot").read_text()
    control = (ROOT / "debian/control").read_text()

    assert "DEBIAN_SUITE=trixie" in versions
    assert "GEMS_SUITE=stable" in versions
    assert 'GEMS_REPO_URL="https://quinn.tarxz.zip/gems"' in versions
    assert "@GEMS_REPO_URL@ @GEMS_SUITE@ main" in gems_list
    assert "$CONFIG_DIR/archives/gems.list.chroot" in build
    assert "$CONFIG_DIR/archives/gems.key.chroot" in build
    assert "$CONFIG_DIR/package-lists/debknife.list.chroot" in build
    assert "--mode debian" in build
    assert "--security false" in build
    assert "--firmware-chroot false" in build
    assert "--debootstrap-options" in build
    assert "podman run" in build
    assert 'cd "$BUILD_DIR"' in build
    assert "network-manager" in build
    for pkg in (
        "bootc",
        "bootupd",
        "podman",
        "skopeo",
        "python3-urwid",
        "openssl",
        "cryptsetup-bin",
    ):
        assert pkg in build
    assert "DEBKNIFE_IMAGE" in build
    assert "DEBKNIFE_LOCAL_DEB" in build
    assert "DEBKNIFE_OFFLINE_IMAGE" in build
    assert "local packages=(\n    debknife bootc" in build
    assert "/etc/debknife/config.toml" in build
    assert "debknife" in control and "python3-urwid" in control
    assert "pybuild-plugin-pyproject" in control


def test_example_config_parses_and_example_image_is_valid():
    example = (ROOT / "iso/templates/config.toml.example").read_text()
    data = tomllib.loads(example)
    assert "image" not in data  # unset by default so the TUI prompts
    assert parse_image_ref("ghcr.io/projectbluefin/dakota:stable").canonical == (
        "ghcr.io/projectbluefin/dakota:stable"
    )


def test_renovate_and_ci_config():
    renovate = (ROOT / "renovate.json5").read_text()
    for manager in ("pep621", "github-actions", "regex"):
        assert manager in renovate
    assert "iso/versions" in renovate
    ci = (ROOT / ".github/workflows/ci.yml").read_text()
    for step in ("ruff check", "pytest", "hypothesis", "e2e", "property", "integration", "vm-e2e"):
        assert step in ci
    release = (ROOT / ".github/workflows/release.yml").read_text()
    assert "SHA256SUMS" in release and "tags: ['v*']" in release
