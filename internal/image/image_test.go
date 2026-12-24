package image

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/HuntedRaven7/Geode/internal/runner"
)

func TestParseImageRef(t *testing.T) {
	ref, err := ParseImageRef("ghcr.io/projectbluefin/dakota:stable")
	if err != nil {
		t.Fatal(err)
	}
	if ref.Canonical() != "ghcr.io/projectbluefin/dakota:stable" ||
		ref.SkopeoRef() != "docker://ghcr.io/projectbluefin/dakota:stable" {
		t.Fatalf("unexpected canonical/skopeo ref: %+v", ref)
	}
	ref, err = ParseImageRef("dakota")
	if err != nil || ref.Canonical() != "docker.io/library/dakota:latest" {
		t.Fatalf("unexpected short ref: %+v %v", ref, err)
	}
	ref, err = ParseImageRef("oci:/opt/geode/image:latest")
	if err != nil || ref.Transport != "oci" || ref.SkopeoRef() != "oci:/opt/geode/image:latest" {
		t.Fatalf("unexpected oci ref: %+v %v", ref, err)
	}
	for _, bad := range []string{"", "bad ref", "-nope", "repo:bad:tag", "repo@sha256:short"} {
		if _, err := ParseImageRef(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestBackendDetectionWithWhiteouts(t *testing.T) {
	layers := [][]string{
		{"/usr/bin/bootc", ComposefsMarker, "/usr/lib/bootc/x.efi"},
		{".wh." + strings.TrimPrefix(ComposefsMarker, "/"), "/etc/ostree/prepare-root.conf"},
	}
	markers := DetectBackendFromLayers(layers)
	if !markers.HasBootcBinary || markers.HasComposefsMarker || !markers.HasOSTreePrepareRoot {
		t.Fatalf("unexpected markers: %+v", markers)
	}
	if markers.Backend() != "ostree" {
		t.Fatalf("expected ostree backend, got %s", markers.Backend())
	}
	parsed := MarkersFromProbeOutput("/usr/bin/bootc\n" + ComposefsMarker + "\n/usr/lib/bootc/a.efi\n")
	if parsed.Backend() != "composefs" || !parsed.HasBootcBinary || len(parsed.UKIFiles) != 1 {
		t.Fatalf("unexpected probe markers: %+v", parsed)
	}
}

type fakeRunner struct {
	responses map[string]struct {
		code int
		out  string
		err  string
	}
	calls [][]string
}

func (f *fakeRunner) Run(_ context.Context, argv []string, _ runner.Options) (runner.Result, error) {
	f.calls = append(f.calls, argv)
	key := strings.Join(argv[:min(2, len(argv))], " ")
	if r, ok := f.responses[key]; ok {
		return runner.Result{Argv: argv, Stdout: r.out, Stderr: r.err, ExitCode: r.code}, nil
	}
	return runner.Result{Argv: argv}, nil
}

func TestInspectImageAndArchMismatch(t *testing.T) {
	arch, err := ExpectedOCIArch("amd64")
	if err != nil || arch != "amd64" {
		t.Fatalf("unexpected arch %q %v", arch, err)
	}
	r := &fakeRunner{responses: map[string]struct {
		code int
		out  string
		err  string
	}{
		"skopeo inspect": {out: fmt.Sprintf(
			`{"Architecture":"amd64","Os":"linux","Digest":"sha256:%s","Labels":{}}`, strings.Repeat("a", 64),
		)},
		"podman pull": {},
		"podman run":  {out: "/usr/bin/bootc\n" + ComposefsMarker + "\n"},
	}}
	inspection, err := InspectImage(context.Background(), r, "ghcr.io/example/bootc:latest",
		InspectOptions{Probe: true, Machine: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Backend() != "composefs" || inspection.Digest == "" {
		t.Fatalf("unexpected inspection: %+v", inspection)
	}
	if TLSArgs(inspection.Ref) != nil {
		t.Fatal("public registry should not disable TLS")
	}
	localRef, _ := ParseImageRef("localhost:5000/example/bootc:latest")
	if !reflect.DeepEqual(TLSArgs(localRef), []string{"--tls-verify=false"}) {
		t.Fatal("loopback registry should allow plain HTTP")
	}
}

func TestInspectLocalImage(t *testing.T) {
	r := &fakeRunner{responses: map[string]struct {
		code int
		out  string
		err  string
	}{
		"podman image": {out: `[{"Architecture":"amd64","Os":"linux","Id":"sha256:` + strings.Repeat("c", 64) + `"}]`},
	}}
	inspection, err := InspectLocalImage(context.Background(), r,
		"ghcr.io/example/bootc:latest", "amd64")
	if err != nil || inspection.Digest == "" || len(inspection.Warnings) == 0 {
		t.Fatalf("unexpected local inspection: %+v %v", inspection, err)
	}
}
