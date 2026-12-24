// Command faketool is a single Go shim invoked under tool names (skopeo,
// podman, bootc, sfdisk, ...) by the Go e2e test suite. It logs every argv and
// stdin as JSONL to $FAKE_TOOLCHAIN_LOG and captures deployment contents to
// $FAKE_CAPTURE_DIR, without touching real disks or registries.
package main

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func uuidFor(value string) string {
	sum := sha256.Sum256([]byte(value))
	h := hex.EncodeToString(sum[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(v)
}

func copyDir(src, dest string) error {
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func main() {
	tool := filepath.Base(os.Args[0])
	argv := os.Args[1:]
	stdin, _ := io.ReadAll(os.Stdin)

	if logPath := os.Getenv("FAKE_TOOLCHAIN_LOG"); logPath != "" {
		entry := map[string]any{"tool": tool, "argv": argv, "stdin": string(stdin)}
		if data, err := json.Marshal(entry); err == nil {
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(data, '\n'))
				_ = f.Close()
			}
		}
	}
	failKey := "FAKE_FAIL_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(tool))
	if os.Getenv(failKey) != "" {
		fmt.Fprintf(os.Stderr, "simulated %s failure\n", tool)
		os.Exit(1)
	}

	switch tool {
	case "podman":
		if len(argv) >= 2 && argv[0] == "image" && argv[1] == "inspect" {
			printJSON([]map[string]any{{
				"Architecture": envOr("FAKE_LOCAL_ARCH", "amd64"),
				"Os":           "linux",
				"Id":           "sha256:" + strings.Repeat("c", 64),
				"Config": map[string]any{
					"Labels": map[string]string{"org.opencontainers.image.title": "cached-bootc"},
				},
			}})
			return
		}
		if len(argv) > 0 && argv[0] == "run" &&
			strings.Contains(strings.Join(argv, " "), "for p in /usr/lib/composefs") {
			fmt.Println(envOr("FAKE_IMAGE_MARKERS",
				"/usr/bin/bootc\n/usr/lib/composefs/setup-root-conf.toml"))
			return
		}
	case "skopeo":
		if len(argv) > 0 && argv[0] == "copy" {
			return
		}
		printJSON(map[string]any{
			"Architecture": envOr("FAKE_SKOPEO_ARCH", "amd64"),
			"Os":           envOr("FAKE_SKOPEO_OS", "linux"),
			"Digest":       envOr("FAKE_SKOPEO_DIGEST", "sha256:"+strings.Repeat("a", 64)),
			"Created":      "2026-01-01T00:00:00Z",
			"Labels":       map[string]string{},
		})
		return
	case "lsblk":
		hasPartType := false
		for _, arg := range argv {
			if strings.Contains(arg, "PARTTYPE") {
				hasPartType = true
			}
		}
		if hasPartType {
			rootPart := envOr("FAKE_ROOT_PART", "/dev/sda3")
			printJSON([]map[string]any{{
				"name": "sda", "type": "disk",
				"children": []map[string]any{
					{"name": "sda1", "type": "part",
						"parttype": "C12A7328-F81F-11D2-BA4B-00A0C93EC93B", "path": "/dev/sda1"},
					{"name": "sda3", "type": "part",
						"parttype": "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709", "path": rootPart},
				},
			}})
			return
		}
		size := int64(40 * 1024 * 1024 * 1024)
		if s := os.Getenv("FAKE_DISK_SIZE"); s != "" {
			size, _ = strconv.ParseInt(s, 10, 64)
		}
		printJSON(map[string]any{
			"blockdevices": []map[string]any{{
				"name": "sda", "path": "/dev/sda", "type": "disk",
				"size": size, "model": "Fake SSD", "tran": "sata",
			}},
		})
		return
	case "blkid":
		device := "/dev/sda"
		if len(argv) > 0 {
			device = argv[len(argv)-1]
		}
		if uuid := os.Getenv("FAKE_BLKID_UUID"); uuid != "" {
			fmt.Println(uuid)
		} else {
			fmt.Println(uuidFor(device))
		}
		return
	case "bootc":
		if len(argv) >= 2 && argv[0] == "install" && argv[1] == "mount" {
			deploy := argv[len(argv)-1]
			etc := filepath.Join(deploy, "etc")
			if err := os.MkdirAll(etc, 0o755); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			_ = os.WriteFile(filepath.Join(etc, "passwd"),
				[]byte(envOr("FAKE_SEED_PASSWD", "root:x:0:0:root:/root:/bin/bash\n")), 0o644)
			_ = os.WriteFile(filepath.Join(etc, "group"),
				[]byte(envOr("FAKE_SEED_GROUP", "root:x:0:\nsudo:x:27:\nwheel:x:10:\n")), 0o644)
			return
		}
	case "umount":
		if capture := os.Getenv("FAKE_CAPTURE_DIR"); capture != "" && len(argv) >= 2 {
			mounted := argv[len(argv)-1]
			if info, err := os.Stat(mounted); err == nil && info.IsDir() {
				if _, err := os.Stat(filepath.Join(mounted, "etc/passwd")); err == nil {
					_ = copyDir(mounted, filepath.Join(capture, "deployment"))
				}
			}
		}
		return
	case "openssl":
		if len(argv) >= 3 && argv[0] == "passwd" && argv[1] == "-6" && argv[2] == "-stdin" {
			sum := sha512.Sum512([]byte(strings.TrimSpace(string(stdin))))
			digest := hex.EncodeToString(sum[:])
			body := (digest + digest)[:86]
			fmt.Printf("$6$abcdefghijklmnop$%s\n", body)
			return
		}
	case "nmcli":
		joined := strings.Join(argv, " ")
		if strings.Contains(joined, "general") {
			fmt.Println("connected")
		} else if strings.Contains(joined, "wifi") && strings.Contains(joined, "list") {
			fmt.Println("MyWifi:80:WPA2")
			fmt.Println("OpenNet:55:")
		}
		return
	}
}
