package pipkin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const demoFirmwareFile = "pipkin-demo.bin"

type firmwareHTTPFixture struct {
	server   *httptest.Server
	source   firmwareSource
	files    map[string][]byte
	metadata map[string]any
	requests []string
}

func newFirmwareHTTPFixture(t *testing.T) *firmwareHTTPFixture {
	t.Helper()
	r := testFirmwareRelease(t, "2.0.0")
	f := &firmwareHTTPFixture{files: map[string][]byte{}}
	for i := range r.Manifest.Images {
		image := &r.Manifest.Images[i]
		data := buildTestESPImage(r.Manifest.Version, r.Manifest.SourceRevision)
		if image.Role == "partition-table" {
			data = testPartitionTable()
		}
		image.Size = int64(len(data))
		image.SHA256 = sha256Hex(data)
		f.files[image.File] = data
	}
	f.files["firmware.json"], _ = json.Marshal(r.Manifest)
	f.refreshChecksums()
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		f.requests = append(f.requests, request.URL.Path)
		if request.URL.Path == "/releases/latest" || request.URL.Path == "/releases/tags/v2.0.0" {
			json.NewEncoder(w).Encode(f.metadata)
			return
		}
		if name, ok := strings.CutPrefix(request.URL.Path, "/download/v2.0.0/"); ok {
			if data, ok := f.files[name]; ok {
				w.Write(data)
				return
			}
		}
		http.NotFound(w, request)
	}))
	t.Cleanup(f.server.Close)
	var assets []map[string]string
	for name := range f.files {
		assets = append(assets, map[string]string{"name": name, "browser_download_url": f.server.URL + "/download/v2.0.0/" + name})
	}
	f.metadata = map[string]any{"tag_name": "v2.0.0", "draft": false, "prerelease": false, "assets": assets}
	f.source = firmwareSource{api: f.server.URL, downloads: f.server.URL + "/download", client: f.server.Client()}
	return f
}

func (f *firmwareHTTPFixture) refreshChecksums() {
	var sums strings.Builder
	for name, data := range f.files {
		if name == "SHA256SUMS" {
			continue
		}
		fmt.Fprintf(&sums, "%s  %s\n", sha256Hex(data), name)
	}
	f.files["SHA256SUMS"] = []byte(sums.String())
}

func (f *firmwareHTTPFixture) alterManifest(change func(map[string]any)) {
	var manifest map[string]any
	json.Unmarshal(f.files["firmware.json"], &manifest)
	change(manifest)
	f.files["firmware.json"], _ = json.Marshal(manifest)
	f.refreshChecksums()
}

func TestFirmwareReleaseStagesOneFrozenStableVersion(t *testing.T) {
	f := newFirmwareHTTPFixture(t)
	r, err := f.source.stage(context.Background(), "", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if r.Tag != "v2.0.0" || len(r.Manifest.Images) != 3 {
		t.Fatal("incorrect release", r)
	}
	for name, data := range f.files {
		if strings.HasSuffix(name, ".bin") {
			got, err := os.ReadFile(filepath.Join(r.Folder, name))
			if err != nil || string(got) != string(data) {
				t.Fatal("staged image does not match release", name, err)
			}
		}
	}
	latest := 0
	for _, request := range f.requests {
		if request == "/releases/latest" {
			latest++
		} else if !strings.HasPrefix(request, "/download/v2.0.0/") {
			t.Fatal("download escaped frozen version", request)
		}
	}
	if latest != 1 {
		t.Fatal("latest firmware release was resolved more than once")
	}
}

func TestFirmwareReleaseGitHubCLI(t *testing.T) {
	dir := t.TempDir()
	if data, err := exec.Command("go", "build", "-o", filepath.Join(dir, executableName("gh")), "./testdata/gh").CombinedOutput(); err != nil {
		t.Fatalf("building gh fixture: %v\n%s", err, data)
	}
	t.Setenv("PATH", dir)
	t.Setenv("GH_PROMPT_DISABLED", "0")
	for _, mode := range []string{"latest", "tag", "missing", "signed-out", "failed", "invalid", "draft", "oversized", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			f := newFirmwareHTTPFixture(t)
			f.source.preferGH = true
			ctx := context.Background()
			version, endpoint := "", "latest"
			fallback, reject := false, false
			switch mode {
			case "tag":
				version, endpoint = "2.0.0", "tags/v2.0.0"
			case "missing":
				t.Setenv("PATH", t.TempDir())
				fallback = true
			case "signed-out", "failed":
				fallback = true
			case "invalid", "draft", "oversized":
				reject = true
			case "cancelled":
				ctx = cancelledContext()
				f.source.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
					t.Error("attempted an HTTP fallback after cancellation")
					return nil, context.Canceled
				})
				reject = true
			}
			log := filepath.Join(t.TempDir(), "calls")
			t.Setenv("PIPKIN_TEST_GH_LOG", log)
			t.Setenv("PIPKIN_TEST_GH_MODE", mode)
			f.metadata["draft"] = mode == "draft"
			data, err := json.Marshal(f.metadata)
			if err != nil {
				t.Fatal(err)
			}
			f.metadata["draft"] = false // The anonymous endpoint always has a valid response.
			if mode == "invalid" {
				data = []byte("not JSON")
			}
			t.Setenv("PIPKIN_TEST_GH_RESPONSE", string(data))
			release, err := f.source.stage(ctx, version, t.TempDir(), false)
			if release != nil {
				defer release.close()
			}
			if mode != "missing" && mode != "cancelled" {
				calls, readErr := os.ReadFile(log)
				if readErr != nil || string(calls) != "1|api|--hostname|github.com|repos/damian-w/pipkin/releases/"+endpoint+"\n" {
					t.Fatalf("unexpected gh invocation: %q, %v", calls, readErr)
				}
			}
			if reject {
				if err == nil || len(f.requests) != 0 || mode == "cancelled" && !errors.Is(err, context.Canceled) ||
					mode == "oversized" && !errors.Is(err, errReadTooLarge) {
					t.Fatalf("expected failure without fallback, got %v, HTTP %v", err, f.requests)
				}
				return
			}
			if err != nil || release == nil || release.Tag != "v2.0.0" || len(f.requests) == 0 {
				t.Fatal("failed to stage release", err, f.requests)
			}
			requests := f.requests
			if fallback {
				if requests[0] != "/releases/latest" {
					t.Fatal("missing anonymous fallback", requests)
				}
				requests = requests[1:]
			}
			for _, request := range requests {
				if !strings.HasPrefix(request, "/download/v2.0.0/") {
					t.Fatal("unexpected HTTP request", request)
				}
			}
		})
	}
}

func TestFirmwareReleaseRejectsIncompleteCorruptAndUnsafeAssets(t *testing.T) {
	for _, scenario := range []string{"draft", "prerelease", "branch", "missing-asset", "wrong-repository", "duplicate-assets", "bad-sums", "changed-manifest", "trailing-manifest", "unknown-schema-field", "other-board", "changed-image", "truncated-image", "unsafe-file", "wrong-app", "wrong-partitions"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFirmwareHTTPFixture(t)
			switch scenario {
			case "draft":
				f.metadata["draft"] = true
			case "prerelease":
				f.metadata["prerelease"] = true
			case "branch":
				f.metadata["tag_name"] = "main"
			case "missing-asset":
				delete(f.files, "pipkin.bin")
			case "wrong-repository":
				assets := f.metadata["assets"].([]map[string]string)
				for _, asset := range assets {
					asset["browser_download_url"] = "https://example.com/" + asset["name"]
				}
			case "duplicate-assets":
				assets := f.metadata["assets"].([]map[string]string)
				f.metadata["assets"] = append(assets, assets[0])
			case "bad-sums":
				f.files["SHA256SUMS"] = []byte("not a checksum file")
			case "changed-manifest":
				f.files["firmware.json"] = append(f.files["firmware.json"], ' ')
			case "trailing-manifest":
				f.files["firmware.json"] = append(f.files["firmware.json"], []byte("\n{}")...)
				f.refreshChecksums()
			case "unknown-schema-field":
				f.alterManifest(func(m map[string]any) { m["erase_all"] = true })
			case "other-board":
				f.alterManifest(func(m map[string]any) { m["board"] = "esp32-s3" })
			case "changed-image":
				f.files["pipkin.bin"][100] ^= 1
			case "truncated-image":
				f.files["pipkin.bin"] = f.files["pipkin.bin"][:32]
			case "unsafe-file":
				f.alterManifest(func(m map[string]any) { m["images"].([]any)[0].(map[string]any)["file"] = "../bootloader.bin" })
			case "wrong-app", "wrong-partitions":
				name := "pipkin.bin"
				if scenario == "wrong-app" {
					f.files[name] = buildTestESPImage("9.9.9", strings.Repeat("a", 40))
				} else {
					name = "partition-table.bin"
					f.files[name][12] ^= 1
				}
				digest := sha256Hex(f.files[name])
				f.alterManifest(func(m map[string]any) {
					for _, image := range m["images"].([]any) {
						i := image.(map[string]any)
						if i["file"] == name {
							i["size"] = len(f.files[name])
							i["sha256"] = digest
						}
					}
				})
			}
			parent := t.TempDir()
			if release, err := f.source.stage(context.Background(), "", parent, false); err == nil {
				release.close()
				t.Fatal("unsafe firmware release was accepted")
			}
			entries, _ := os.ReadDir(parent)
			if len(entries) != 0 {
				t.Fatal("failed release left staged executable/images behind")
			}
		})
	}
}

func TestFirmwareReleaseStagesACheckedDemoReel(t *testing.T) {
	for _, scenario := range []string{"staged", "missing", "normal-version", "changed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFirmwareHTTPFixture(t)
			if scenario != "missing" {
				version := "2.0.0-demo"
				if scenario == "normal-version" {
					version = "2.0.0"
				}
				f.files[demoFirmwareFile] = buildTestESPImage(version, strings.Repeat("a", 40))
				f.refreshChecksums()
				if scenario == "changed" {
					f.files[demoFirmwareFile][100] ^= 1
				}
				f.metadata["assets"] = append(f.metadata["assets"].([]map[string]string), map[string]string{
					"name": demoFirmwareFile, "browser_download_url": f.server.URL + "/download/v2.0.0/" + demoFirmwareFile})
			}
			parent := t.TempDir()
			release, err := f.source.stage(context.Background(), "", parent, true)
			if scenario == "staged" {
				if err != nil {
					t.Fatal(err)
				}
				defer release.close()
				got, err := os.ReadFile(filepath.Join(release.Folder, demoFirmwareFile))
				if err != nil || string(got) != string(f.files[demoFirmwareFile]) || release.Manifest.Version != "2.0.0" {
					t.Fatal("demo reel was not staged beside the release", err)
				}
				return
			}
			if err == nil {
				release.close()
				t.Fatal("unsafe demo reel was accepted")
			}
			if scenario == "missing" && !strings.Contains(err.Error(), "has no demo reel") {
				t.Fatal(err)
			}
			if entries, _ := os.ReadDir(parent); len(entries) != 0 {
				t.Fatal("failed demo reel left staged images behind")
			}
		})
	}
}

func TestFirmwareReleaseExplicitStableVersionAndCancellation(t *testing.T) {
	f := newFirmwareHTTPFixture(t)
	r, err := f.source.stage(context.Background(), "v2.0.0", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	r.close()
	if f.requests[0] != "/releases/tags/v2.0.0" {
		t.Fatal("explicit version used latest endpoint", f.requests)
	}
	ctx := cancelledContext()
	if _, err := f.source.stage(ctx, "", t.TempDir(), false); err == nil {
		t.Fatal("cancelled firmware request succeeded")
	}
	for _, invalid := range []string{"../main", "main", "v1.0.0-beta", "v1.00.0"} {
		if _, err := f.source.stage(context.Background(), invalid, t.TempDir(), false); err == nil {
			t.Fatal("invalid release version accepted", invalid)
		}
	}
}
