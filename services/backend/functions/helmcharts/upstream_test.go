package helmcharts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"justapps-backend/pkg/models"
)

// fakeRegistry serves one Helm chart as an OCI artifact behind the anonymous
// bearer-token flow that ghcr.io uses.
func fakeRegistry(t *testing.T, repository string, versions map[string][]byte) *httptest.Server {
	t.Helper()
	var server *httptest.Server
	blobs := map[string][]byte{}
	manifests := map[string][]byte{}
	for version, data := range versions {
		layerDigest := "sha256:" + Digest(data)
		config, _ := json.Marshal(map[string]any{"name": "app", "version": version, "appVersion": "app-" + version, "description": "from oci"})
		configDigest := "sha256:" + Digest(config)
		blobs[layerDigest] = data
		blobs[configDigest] = config
		manifest, _ := json.Marshal(map[string]any{
			"schemaVersion": 2,
			"config":        map[string]any{"mediaType": "application/vnd.cncf.helm.config.v1+json", "digest": configDigest, "size": len(config)},
			"layers":        []any{map[string]any{"mediaType": helmChartLayerMediaType, "digest": layerDigest, "size": len(data)}},
		})
		manifests[strings.ReplaceAll(version, "+", "_")] = manifest
	}
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") != "repository:"+repository+":pull" {
				http.Error(w, "bad scope", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"token":"anon"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer anon" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="test",scope="repository:%s:pull"`, server.URL, repository))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		prefix := "/v2/" + repository + "/"
		switch {
		case r.URL.Path == prefix+"tags/list":
			tags := []string{"latest", "not-semver"}
			for tag := range manifests {
				tags = append(tags, tag)
			}
			json.NewEncoder(w).Encode(map[string]any{"name": repository, "tags": tags})
		case strings.HasPrefix(r.URL.Path, prefix+"manifests/"):
			manifest, ok := manifests[strings.TrimPrefix(r.URL.Path, prefix+"manifests/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", ociManifestMediaType)
			w.Write(manifest)
		case strings.HasPrefix(r.URL.Path, prefix+"blobs/"):
			blob, ok := blobs[strings.TrimPrefix(r.URL.Path, prefix+"blobs/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(blob)
		default:
			http.NotFound(w, r)
		}
	}))
	return server
}

func chartPackage(t *testing.T, name, version string) []byte {
	t.Helper()
	data, err := PackageFiles(name, map[string][]byte{
		"Chart.yaml": []byte(fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\n", name, version)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestOCIListAndDownload(t *testing.T) {
	versions := map[string][]byte{
		"1.0.0":       chartPackage(t, "app", "1.0.0"),
		"1.1.0":       chartPackage(t, "app", "1.1.0"),
		"2.0.0-rc.1":  chartPackage(t, "app", "2.0.0-rc.1"),
		"1.1.1+build": chartPackage(t, "app", "1.1.1+build"),
	}
	server := fakeRegistry(t, "org/charts/app", versions)
	defer server.Close()

	ref, err := ParseUpstreamRef("oci://"+strings.TrimPrefix(server.URL, "https://")+"/org/charts/app", "")
	if err != nil {
		t.Fatal(err)
	}
	client := NewUpstreamClientWithAuth(server.Client(), "", "")
	found, warnings, err := client.ListVersions(context.Background(), ref, VersionFilter{}, map[string]bool{"1.0.0": true})
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings %v", warnings)
	}
	got := []string{}
	for _, version := range found {
		got = append(got, version.Version)
	}
	if strings.Join(got, ",") != "1.1.1+build,1.1.0,1.0.0" {
		t.Fatalf("unexpected versions %v", got)
	}
	if found[0].AppVersion != "app-1.1.1+build" || found[0].Digest != Digest(versions["1.1.1+build"]) {
		t.Fatalf("metadata was not read from the manifest: %+v", found[0])
	}
	if found[2].URL != "" {
		t.Fatal("known versions must not be inspected again")
	}

	data, err := client.Download(context.Background(), found[1].URL, found[1].Digest)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if Digest(data) != Digest(versions["1.1.0"]) {
		t.Fatal("downloaded package differs")
	}
	if _, err := client.Download(context.Background(), found[1].URL, "0000"); err == nil {
		t.Fatal("a digest mismatch must fail")
	}
}

func TestHTTPRepositoryListAndDependencyResolution(t *testing.T) {
	redis := chartPackage(t, "redis", "17.2.0")
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml":
			fmt.Fprintf(w, `apiVersion: v1
entries:
  redis:
    - name: redis
      version: 17.2.0
      appVersion: "7.2"
      digest: %s
      urls: [redis-17.2.0.tgz]
    - name: redis
      version: 16.0.0
      urls: [%s/redis-16.0.0.tgz]
`, Digest(redis), server.URL)
		case "/redis-17.2.0.tgz":
			w.Write(redis)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewUpstreamClientWithAuth(server.Client(), "", "")
	ref, _ := ParseUpstreamRef(server.URL, "redis")
	found, _, err := client.ListVersions(context.Background(), ref, VersionFilter{Constraint: ">=17"}, nil)
	if err != nil || len(found) != 1 || found[0].URL != server.URL+"/redis-17.2.0.tgz" || found[0].AppVersion != "7.2" {
		t.Fatalf("unexpected result %+v %v", found, err)
	}

	files := map[string][]byte{
		"Chart.yaml": []byte(fmt.Sprintf(`apiVersion: v2
name: demo
version: 1.0.0
dependencies:
  - name: redis
    version: ">=17.0.0"
    repository: %s
  - name: common
    version: 1.0.0
    repository: "@bitnami"
  - name: local
    version: 0.1.0
    repository: file://../local
`, server.URL)),
	}
	info, err := ParseChartYAML(files["Chart.yaml"])
	if err != nil {
		t.Fatal(err)
	}
	resolver := DependencyResolver{
		Client:   client,
		ChartDir: "deploy/demo",
		LoadLocal: func(_ context.Context, dir string) (map[string][]byte, error) {
			if dir != "deploy/local" {
				return nil, fmt.Errorf("unexpected dir %s", dir)
			}
			return map[string][]byte{"Chart.yaml": []byte("apiVersion: v2\nname: local\nversion: 0.1.0\n")}, nil
		},
	}
	warnings := resolver.Resolve(context.Background(), files, info)
	if _, ok := files["charts/redis-17.2.0.tgz"]; !ok {
		t.Fatal("redis should have been downloaded into charts/")
	}
	if _, ok := files["charts/local/Chart.yaml"]; !ok {
		t.Fatal("file:// dependency should have been vendored")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "common") {
		t.Fatalf("expected exactly one warning for the alias dependency, got %v", warnings)
	}

	data, err := PackageFiles("demo", files)
	if err != nil {
		t.Fatal(err)
	}
	packaged, err := InspectPackage(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range packaged.Dependencies[:1] {
		if !IsDependencyVendored(dep, packaged.Vendored) {
			t.Fatalf("%s should be vendored in the package", dep.Name)
		}
	}
}

func TestAddressGuard(t *testing.T) {
	strict := &addressGuard{}
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.5", "::1"} {
		if err := strict.check(context.Background(), host); err == nil {
			t.Errorf("%s should be refused", host)
		}
	}
	if err := strict.check(context.Background(), "140.82.112.3"); err != nil {
		t.Errorf("public address refused: %v", err)
	}
	permissive := &addressGuard{allowPrivate: true}
	if err := permissive.check(context.Background(), "10.0.0.5"); err != nil {
		t.Errorf("private address should be allowed: %v", err)
	}
	if err := permissive.check(context.Background(), "169.254.169.254"); err == nil {
		t.Error("link-local must stay refused")
	}
}

func TestNewUpstreamClientRefusesLoopback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	client := NewUpstreamClient(models.HelmSettings{AllowPrivateNetworks: true}, false)
	if _, err := client.Get(server.URL); err == nil {
		t.Fatal("loopback upstreams must be refused")
	}
}
