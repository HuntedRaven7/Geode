"""Integration tests against a real skopeo binary and an in-process OCI registry.

The registry serves a minimal but valid OCI image (manifest + config + layer),
so the full ``skopeo inspect`` path in ``image.inspect_image`` is exercised
without needing Docker Hub or network access. ``probe=False`` is used because
the synthetic layer has no runnable ``/bin/sh``.
"""

from __future__ import annotations

import gzip
import hashlib
import io
import json
import shutil
import tarfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import pytest

from debknife.image import ImageCheckError, inspect_image
from debknife.runner import SubprocessRunner

pytestmark = pytest.mark.integration


def sha256_digest(data: bytes) -> str:
    return "sha256:" + hashlib.sha256(data).hexdigest()


def build_oci_artifacts(arch: str = "amd64") -> tuple[bytes, bytes, str, dict[str, bytes]]:
    config = {
        "architecture": arch,
        "os": "linux",
        "config": {"Labels": {"org.opencontainers.image.title": "debknife-test-os"}},
        "rootfs": {"type": "layers", "diff_ids": ["sha256:" + "0" * 64]},
        "history": [],
    }
    config_bytes = json.dumps(config).encode()
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as tar:
        marker = b"#!/bin/sh\nexit 0\n"
        info = tarfile.TarInfo("usr/bin/bootc")
        info.size = len(marker)
        tar.addfile(info, io.BytesIO(marker))
    layer_bytes = gzip.compress(buf.getvalue())
    manifest = {
        "schemaVersion": 2,
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": {
            "mediaType": "application/vnd.oci.image.config.v1+json",
            "digest": sha256_digest(config_bytes),
            "size": len(config_bytes),
        },
        "layers": [
            {
                "mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
                "digest": sha256_digest(layer_bytes),
                "size": len(layer_bytes),
            }
        ],
    }
    manifest_bytes = json.dumps(manifest).encode()
    blobs = {
        sha256_digest(config_bytes): config_bytes,
        sha256_digest(layer_bytes): layer_bytes,
    }
    return manifest_bytes, config_bytes, sha256_digest(manifest_bytes), blobs


class RegistryServer:
    def __init__(self, arch: str = "amd64") -> None:
        self.manifest, self.config, self.manifest_digest, self.blobs = build_oci_artifacts(arch)
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, fmt: str, *args: Any) -> None:
                return

            def _send(self, body: bytes, content_type: str, digest: str, status: int = 200) -> None:
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Docker-Content-Digest", digest)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                if self.command != "HEAD":
                    self.wfile.write(body)

            def do_HEAD(self) -> None:
                self._handle()

            def do_GET(self) -> None:
                self._handle()

            def _handle(self) -> None:
                path = self.path.split("?", 1)[0]
                if path in ("/v2", "/v2/"):
                    self._send(b"{}", "application/json", sha256_digest(b"{}"))
                elif path == "/v2/test/bootc/tags/list":
                    body = json.dumps({"name": "test/bootc", "tags": ["latest"]}).encode()
                    self._send(body, "application/json", sha256_digest(body))
                elif path == "/v2/test/bootc/manifests/latest":
                    self._send(
                        outer.manifest,
                        "application/vnd.oci.image.manifest.v1+json",
                        outer.manifest_digest,
                    )
                elif path.startswith("/v2/test/bootc/blobs/"):
                    digest = path.rsplit("/", 1)[-1]
                    if digest in outer.blobs:
                        self._send(
                            outer.blobs[digest],
                            "application/octet-stream",
                            digest,
                        )
                    else:
                        self._send(b"{}", "application/json", sha256_digest(b"{}"), 404)
                else:
                    self._send(b"{}", "application/json", sha256_digest(b"{}"), 404)

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self.httpd.server_address[1]
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)

    def __enter__(self) -> RegistryServer:
        self.thread.start()
        return self

    def __exit__(self, *exc: object) -> None:
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


@pytest.fixture
def skopeo_available():
    if shutil.which("skopeo") is None:
        pytest.skip("skopeo not installed")
    return SubprocessRunner()


def test_real_skopeo_inspect(skopeo_available):
    with RegistryServer() as registry:
        ref = f"localhost:{registry.port}/test/bootc:latest"
        inspection = inspect_image(skopeo_available, ref, probe=False)
        assert inspection.architecture == "amd64"
        assert inspection.os == "linux"
        assert inspection.digest == registry.manifest_digest
        assert inspection.labels["org.opencontainers.image.title"] == "debknife-test-os"
        assert inspection.ref.canonical == ref


def test_real_skopeo_arch_mismatch(skopeo_available):
    with RegistryServer(arch="arm64") as registry:
        ref = f"localhost:{registry.port}/test/bootc:latest"
        with pytest.raises(ImageCheckError, match="architecture"):
            inspect_image(skopeo_available, ref, probe=False)


def test_real_skopeo_missing_tag(skopeo_available):
    with RegistryServer() as registry:
        ref = f"localhost:{registry.port}/test/bootc:missing"
        with pytest.raises(ImageCheckError, match="cannot inspect"):
            inspect_image(skopeo_available, ref, probe=False)
