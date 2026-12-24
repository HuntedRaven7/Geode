//go:build integration

package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/HuntedRaven7/Geode/internal/runner"
)

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func ociArtifacts(t *testing.T, arch string) ([]byte, string, map[string][]byte) {
	t.Helper()
	config, err := json.Marshal(map[string]any{
		"architecture": arch,
		"os":           "linux",
		"config":       map[string]any{"Labels": map[string]string{"org.opencontainers.image.title": "geode-test-os"}},
		"rootfs":       map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + strings.Repeat("0", 64)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var layerBuf bytes.Buffer
	gz := gzip.NewWriter(&layerBuf)
	tw := tar.NewWriter(gz)
	marker := []byte("#!/bin/sh\nexit 0\n")
	if err := tw.WriteHeader(&tar.Header{Name: "usr/bin/bootc", Mode: 0o755, Size: int64(len(marker))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(marker); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	layer := layerBuf.Bytes()
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{
			"mediaType": "application/vnd.oci.image.config.v1+json",
			"digest":    sha256Digest(config),
			"size":      len(config),
		},
		"layers": []any{map[string]any{
			"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
			"digest":    sha256Digest(layer),
			"size":      len(layer),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[string][]byte{
		sha256Digest(config):   config,
		sha256Digest(layer):    layer,
		sha256Digest(manifest): manifest,
	}
	return manifest, sha256Digest(manifest), blobs
}

func startRegistry(t *testing.T, arch string) (string, string) {
	t.Helper()
	manifest, manifestDigest, blobs := ociArtifacts(t, arch)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Docker-Content-Digest", sha256Digest([]byte("{}")))
		switch {
		case r.URL.Path == "/v2/" || r.URL.Path == "/v2":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{}"))
		case r.URL.Path == "/v2/test/bootc/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"test/bootc","tags":["latest"]}`))
		case r.URL.Path == "/v2/test/bootc/manifests/latest":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			if r.Method != http.MethodHead {
				_, _ = w.Write(manifest)
			}
		case strings.HasPrefix(r.URL.Path, "/v2/test/bootc/blobs/"):
			digest := strings.TrimPrefix(r.URL.Path, "/v2/test/bootc/blobs/")
			blob, ok := blobs[digest]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Docker-Content-Digest", digest)
			if r.Method != http.MethodHead {
				_, _ = w.Write(blob)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), manifestDigest
}

func requireSkopeo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("skopeo"); err != nil {
		t.Skip("skopeo not installed")
	}
}

func TestRealSkopeoInspect(t *testing.T) {
	requireSkopeo(t)
	host, digest := startRegistry(t, "amd64")
	ref := fmt.Sprintf("%s/test/bootc:latest", host)
	inspection, err := InspectImage(context.Background(), &runner.Subprocess{}, ref,
		InspectOptions{Probe: false, Machine: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Architecture != "amd64" || inspection.OS != "linux" || inspection.Digest != digest {
		t.Fatalf("unexpected inspection: %+v", inspection)
	}
	if inspection.Labels["org.opencontainers.image.title"] != "geode-test-os" {
		t.Fatalf("unexpected labels: %+v", inspection.Labels)
	}
}

func TestRealSkopeoArchMismatch(t *testing.T) {
	requireSkopeo(t)
	host, _ := startRegistry(t, "arm64")
	ref := fmt.Sprintf("%s/test/bootc:latest", host)
	if _, err := InspectImage(context.Background(), &runner.Subprocess{}, ref,
		InspectOptions{Probe: false, Machine: "amd64"}); err == nil || !strings.Contains(err.Error(), "architecture") {
		t.Fatalf("expected architecture mismatch, got %v", err)
	}
}

func TestRealSkopeoMissingTag(t *testing.T) {
	requireSkopeo(t)
	host, _ := startRegistry(t, "amd64")
	ref := fmt.Sprintf("%s/test/bootc:missing", host)
	if _, err := InspectImage(context.Background(), &runner.Subprocess{}, ref,
		InspectOptions{Probe: false, Machine: "amd64"}); err == nil || !strings.Contains(err.Error(), "cannot inspect") {
		t.Fatalf("expected inspect failure, got %v", err)
	}
}
