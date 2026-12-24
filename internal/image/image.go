// Package image parses container references and verifies bootc compatibility.
package image

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/HuntedRaven7/Geode/internal/runner"
)

var OCIArch = map[string]string{
	"x86_64":  "amd64",
	"amd64":   "amd64",
	"aarch64": "arm64",
	"arm64":   "arm64",
	"armv7l":  "arm",
	"armv6l":  "arm",
	"ppc64le": "ppc64le",
	"s390x":   "s390x",
	"riscv64": "riscv64",
}

var Transports = []string{
	"docker://", "oci:", "oci-archive:", "dir:", "containers-storage:", "oci-layout:",
}

const forbiddenChars = " \t\n\r\x00;|&$`\"'<>?*[]{}~"

const (
	ComposefsMarker = "/usr/lib/composefs/setup-root-conf.toml"
	ProbeScript     = "for p in /usr/lib/composefs/setup-root-conf.toml " +
		"/usr/lib/ostree/prepare-root.conf /etc/ostree/prepare-root.conf " +
		"/usr/bin/bootc /bin/bootc; do [ -e \"$p\" ] && echo \"$p\"; done; " +
		"find /usr/lib/bootc /boot /EFI -maxdepth 3 -type f -name \"*.efi\" 2>/dev/null | head -20"
)

var (
	ostreeMarkers = []string{"/usr/lib/ostree/prepare-root.conf", "/etc/ostree/prepare-root.conf"}
	bootcBinaries = []string{"/usr/bin/bootc", "/bin/bootc"}
	refRE         = mustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`)
	digestRE      = mustCompile(`^sha256:[0-9a-f]{64}$`)
	tagRE         = mustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
)

func mustCompile(expr string) *regexp.Regexp { return regexp.MustCompile(expr) }

// ImageRef is a parsed container image reference.
type ImageRef struct {
	Raw        string
	Transport  string
	Name       string
	Registry   string
	Repository string
	Tag        string
	Digest     string
}

// Canonical returns a fully qualified reference (without transport prefix).
func (r ImageRef) Canonical() string {
	base := r.Registry + "/" + r.Repository
	if r.Digest != "" {
		return base + "@" + r.Digest
	}
	tag := r.Tag
	if tag == "" {
		tag = "latest"
	}
	return base + ":" + tag
}

// SkopeoRef returns the reference in skopeo's transport syntax.
func (r ImageRef) SkopeoRef() string {
	if r.Transport == "docker" {
		return "docker://" + r.Canonical()
	}
	return r.Raw
}

// PodmanRef returns the reference understood by podman.
func (r ImageRef) PodmanRef() string {
	if r.Transport == "docker" {
		return r.Canonical()
	}
	return r.Raw
}

// ParseImageRef parses and validates a container reference.
func ParseImageRef(raw string) (ImageRef, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ImageRef{}, errors.New("insert container: empty image reference")
	}
	if strings.ContainsAny(value, forbiddenChars) || strings.HasPrefix(value, "-") {
		return ImageRef{}, fmt.Errorf("invalid characters in image reference: %q", value)
	}

	transport := "docker"
	name := value
	for _, prefix := range Transports {
		if strings.HasPrefix(value, prefix) {
			if prefix == "docker://" {
				name = strings.TrimPrefix(value, prefix)
			} else {
				transport = strings.TrimSuffix(prefix, ":")
				name = value
			}
			break
		}
	}

	if transport != "docker" || !refRE.MatchString(name) {
		if transport == "docker" {
			return ImageRef{}, fmt.Errorf("invalid image reference: %q", value)
		}
		return ImageRef{Raw: value, Transport: transport, Name: name}, nil
	}

	var digest, tag string
	if i := strings.Index(name, "@"); i >= 0 {
		name, digest = name[:i], name[i+1:]
		if !digestRE.MatchString(digest) {
			return ImageRef{}, errors.New("digest must be sha256:<64 hex digits>")
		}
	}
	if last := name[strings.LastIndex(name, "/")+1:]; strings.Contains(last, ":") {
		idx := strings.LastIndex(name, ":")
		name, tag = name[:idx], name[idx+1:]
		if !tagRE.MatchString(tag) {
			return ImageRef{}, fmt.Errorf("invalid tag: %q", tag)
		}
	}
	if strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		return ImageRef{}, fmt.Errorf("invalid image reference: %q", value)
	}
	parts := strings.Split(name, "/")
	if len(parts) == 0 || slices.Contains(parts, "") {
		return ImageRef{}, fmt.Errorf("invalid image reference: %q", value)
	}
	registry := "docker.io"
	repository := name
	first := parts[0]
	if len(parts) > 1 && (strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost") {
		registry = first
		repository = strings.Join(parts[1:], "/")
	} else if len(parts) == 1 && tag == "" && digest == "" {
		tag = "latest"
		repository = "library/" + name
	}
	if repository == "" {
		return ImageRef{}, fmt.Errorf("missing repository in image reference: %q", value)
	}
	return ImageRef{
		Raw: value, Transport: transport, Name: name,
		Registry: registry, Repository: repository, Tag: tag, Digest: digest,
	}, nil
}

// ImageMarkers describes bootc/composefs markers discovered inside an image.
type ImageMarkers struct {
	HasUKI               bool
	HasComposefsMarker   bool
	HasOSTreePrepareRoot bool
	HasBootcBinary       bool
	UKIFiles             []string
}

// Backend returns composefs, ostree, or unknown.
func (m ImageMarkers) Backend() string {
	if m.HasUKI || (m.HasComposefsMarker && !m.HasOSTreePrepareRoot) {
		return "composefs"
	}
	if m.HasOSTreePrepareRoot {
		return "ostree"
	}
	return "unknown"
}

// DetectBackendFromLayers inspects file paths from OCI layers (base -> top),
// honoring OCI whiteouts so deleted upper-layer markers are not reported.
func DetectBackendFromLayers(layers [][]string) ImageMarkers {
	var markers ImageMarkers
	seen := map[string]bool{}
	whiteouts := map[string]bool{}
	opaqueDirs := map[string]bool{}
	for i := len(layers) - 1; i >= 0; i-- {
		layer := layers[i]
		layerWhiteouts := map[string]bool{}
		layerOpaque := map[string]bool{}
		for _, name := range layer {
			base, parent := pathBase(name)
			if base == ".wh..wh..opq" {
				layerOpaque[parent] = true
			} else if strings.HasPrefix(base, ".wh.") {
				target := strings.TrimPrefix(base, ".wh.")
				if parent != "" {
					target = parent + "/" + target
				}
				layerWhiteouts[target] = true
			}
		}
		for _, path := range layer {
			if seen[path] {
				continue
			}
			filename, _ := pathBase(path)
			if strings.HasPrefix(filename, ".wh.") {
				continue
			}
			hidden := false
			for w := range whiteouts {
				if path == w || strings.HasPrefix(path, strings.TrimSuffix(w, "/")+"/") {
					hidden = true
					break
				}
			}
			if hidden {
				continue
			}
			for parent := range opaqueDirs {
				if parent == "" || strings.HasPrefix(path, strings.TrimSuffix(parent, "/")+"/") {
					hidden = true
					break
				}
			}
			if hidden {
				continue
			}
			seen[path] = true
			switch {
			case path == ComposefsMarker:
				markers.HasComposefsMarker = true
			case slices.Contains(ostreeMarkers, path):
				markers.HasOSTreePrepareRoot = true
			case slices.Contains(bootcBinaries, path):
				markers.HasBootcBinary = true
			}
			lower := strings.ToLower(path)
			if strings.HasSuffix(lower, ".efi") || strings.HasSuffix(lower, ".efi.addon") ||
				strings.Contains(lower, "/ukis/") {
				markers.HasUKI = true
				markers.UKIFiles = append(markers.UKIFiles, path)
			}
		}
		for w := range layerWhiteouts {
			whiteouts[w] = true
		}
		for d := range layerOpaque {
			opaqueDirs[d] = true
		}
	}
	return markers
}

func pathBase(p string) (string, string) {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:], p[:i]
	}
	return p, ""
}

// MarkersFromProbeOutput parses the fixed probe script output.
func MarkersFromProbeOutput(text string) ImageMarkers {
	var markers ImageMarkers
	for _, line := range strings.Split(text, "\n") {
		path := strings.TrimSpace(line)
		switch {
		case path == "":
			continue
		case path == ComposefsMarker:
			markers.HasComposefsMarker = true
		case slices.Contains(ostreeMarkers, path):
			markers.HasOSTreePrepareRoot = true
		case slices.Contains(bootcBinaries, path):
			markers.HasBootcBinary = true
		default:
			markers.HasUKI = true
			markers.UKIFiles = append(markers.UKIFiles, path)
		}
	}
	return markers
}

// ProbeImageFiles probes a pulled image for bootc/composefs markers.
func ProbeImageFiles(ctx context.Context, r runner.Runner, ref ImageRef) (ImageMarkers, bool) {
	argv := []string{
		"podman", "run", "--rm", "--entrypoint=", ref.PodmanRef(),
		"/bin/sh", "-c", ProbeScript,
	}
	res, err := r.Run(ctx, argv, runner.Options{AllowFailure: true})
	if err != nil || res.ExitCode != 0 {
		return ImageMarkers{}, false
	}
	return MarkersFromProbeOutput(res.Stdout), true
}

// ImageInspection is the result of verifying an image before installing it.
type ImageInspection struct {
	Ref          ImageRef
	Digest       string
	Architecture string
	OS           string
	Created      string
	Labels       map[string]string
	Markers      ImageMarkers
	Warnings     []string
}

// Backend returns the detected storage backend.
func (i ImageInspection) Backend() string { return i.Markers.Backend() }

// ExpectedOCIArch maps a host machine architecture to its OCI name.
func ExpectedOCIArch(machine string) (string, error) {
	if machine == "" {
		machine = runtime.GOARCH
	}
	arch, ok := OCIArch[machine]
	if !ok {
		return "", fmt.Errorf("unsupported host architecture: %s", machine)
	}
	return arch, nil
}

// AuthArgs returns skopeo/podman authentication flags for a pull secret path.
func AuthArgs(pullSecret string) []string {
	if pullSecret == "" {
		return nil
	}
	return []string{"--authfile", pullSecret}
}

// TLSArgs allows plain HTTP for loopback registries (local mirrors/CI).
func TLSArgs(ref ImageRef) []string {
	if strings.HasPrefix(ref.Registry, "localhost") ||
		strings.HasPrefix(ref.Registry, "127.0.0.1") ||
		strings.HasPrefix(ref.Registry, "[::1]") {
		return []string{"--tls-verify=false"}
	}
	return nil
}

// InspectOptions controls image inspection behavior.
type InspectOptions struct {
	PullSecret   string
	Probe        bool
	AllowUnknown bool
	Machine      string
}

type skopeoInspect struct {
	Architecture string            `json:"Architecture"`
	OS           string            `json:"Os"`
	Digest       string            `json:"Digest"`
	Created      string            `json:"Created"`
	Labels       map[string]string `json:"Labels"`
}

// InspectImage verifies a reference exists, matches the host arch, and supports bootc.
func InspectImage(
	ctx context.Context, r runner.Runner, rawRef string, opts InspectOptions,
) (ImageInspection, error) {
	ref, err := ParseImageRef(rawRef)
	if err != nil {
		return ImageInspection{}, err
	}
	arch, err := ExpectedOCIArch(opts.Machine)
	if err != nil {
		return ImageInspection{}, err
	}
	auth := AuthArgs(opts.PullSecret)
	argv := append([]string{"skopeo", "inspect"}, auth...)
	argv = append(argv, TLSArgs(ref)...)
	argv = append(argv, "--override-arch", arch, "--override-os", "linux", ref.SkopeoRef())

	res, err := r.Run(ctx, argv, runner.Options{AllowFailure: true})
	if err != nil {
		return ImageInspection{}, err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = "not found"
		}
		return ImageInspection{}, fmt.Errorf("cannot inspect %s: %s", ref.Canonical(), msg)
	}
	var info skopeoInspect
	if err := json.Unmarshal([]byte(res.Stdout), &info); err != nil {
		return ImageInspection{}, fmt.Errorf("invalid skopeo inspect output for %s: %w", ref.Canonical(), err)
	}
	if info.OS != "" && info.OS != "linux" {
		return ImageInspection{}, fmt.Errorf("image OS is %q, expected 'linux'", info.OS)
	}
	if info.Architecture != "" && info.Architecture != arch {
		return ImageInspection{}, fmt.Errorf(
			"image architecture is %q, host is %q", info.Architecture, arch,
		)
	}
	if info.Architecture == "" {
		info.Architecture = arch
	}
	if info.OS == "" {
		info.OS = "linux"
	}
	inspection := ImageInspection{
		Ref: ref, Digest: info.Digest, Architecture: info.Architecture,
		OS: info.OS, Created: info.Created, Labels: info.Labels,
	}
	if info.Labels == nil {
		inspection.Labels = map[string]string{}
	}

	probed := false
	if opts.Probe && ref.Transport == "docker" {
		pullArgv := append([]string{"podman", "pull"}, auth...)
		pullArgv = append(pullArgv, TLSArgs(ref)...)
		pullArgv = append(pullArgv, ref.PodmanRef())
		sensitive := opts.PullSecret != ""
		pull, err := r.Run(ctx, pullArgv, runner.Options{AllowFailure: true, Sensitive: sensitive})
		if err != nil {
			return ImageInspection{}, err
		}
		if pull.ExitCode != 0 {
			return ImageInspection{}, fmt.Errorf(
				"cannot pull %s: %s", ref.Canonical(), strings.TrimSpace(pull.Stderr),
			)
		}
		markers, ok := ProbeImageFiles(ctx, r, ref)
		if ok {
			inspection.Markers = markers
			probed = true
		} else {
			inspection.Warnings = append(
				inspection.Warnings, "could not probe image for composefs markers; bootc will decide",
			)
		}
	}
	if probed && !inspection.Markers.HasBootcBinary {
		return ImageInspection{}, fmt.Errorf(
			"%s does not contain /usr/bin/bootc; it is not a bootc-compatible OS image",
			ref.Canonical(),
		)
	}
	if inspection.Backend() == "unknown" && !opts.AllowUnknown {
		inspection.Warnings = append(
			inspection.Warnings,
			"composefs/ostree backend not detected from image; bootc will select at install time",
		)
	}
	return inspection, nil
}

// InspectLocalImage validates an image already cached in podman storage (offline installs).
func InspectLocalImage(ctx context.Context, r runner.Runner, rawRef string, machine string) (ImageInspection, error) {
	ref, err := ParseImageRef(rawRef)
	if err != nil {
		return ImageInspection{}, err
	}
	arch, err := ExpectedOCIArch(machine)
	if err != nil {
		return ImageInspection{}, err
	}
	res, err := r.Run(ctx, []string{"podman", "image", "inspect", ref.PodmanRef()},
		runner.Options{AllowFailure: true})
	if err != nil {
		return ImageInspection{}, err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = "not found"
		}
		return ImageInspection{}, fmt.Errorf(
			"image %s is not cached locally for offline install: %s", ref.Canonical(), msg,
		)
	}
	var data []struct {
		Architecture string `json:"Architecture"`
		OS           string `json:"Os"`
		ID           string `json:"Id"`
		Config       struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &data); err != nil || len(data) == 0 {
		return ImageInspection{}, fmt.Errorf("invalid podman image inspect output: %v", err)
	}
	info := data[0]
	if info.OS != "" && info.OS != "linux" {
		return ImageInspection{}, fmt.Errorf("image OS is %q, expected 'linux'", info.OS)
	}
	if info.Architecture != "" && info.Architecture != arch {
		return ImageInspection{}, fmt.Errorf(
			"image architecture is %q, host is %q", info.Architecture, arch,
		)
	}
	if info.Architecture == "" {
		info.Architecture = arch
	}
	if info.OS == "" {
		info.OS = "linux"
	}
	return ImageInspection{
		Ref: ref, Digest: info.ID, Architecture: info.Architecture, OS: info.OS,
		Labels:   info.Config.Labels,
		Warnings: []string{"offline install: bootc will determine the storage backend at install time"},
	}, nil
}
