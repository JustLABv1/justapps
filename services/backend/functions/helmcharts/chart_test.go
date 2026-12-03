package helmcharts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"

	"justapps-backend/pkg/models"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"
)

const sampleChartYAML = `apiVersion: v2
name: demo
version: 1.2.3
appVersion: "4.5"
description: Demo chart
dependencies:
  - name: redis
    version: ">=17.0.0"
    repository: https://charts.example.com
`

func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return buffer.Bytes()
}

func TestInspectPackage(t *testing.T) {
	data := tarball(t, map[string]string{
		"demo/Chart.yaml":              sampleChartYAML,
		"demo/values.yaml":             "replicas: 1\n",
		"demo/charts/redis-17.1.0.tgz": "x",
	})
	info, err := InspectPackage(data)
	if err != nil {
		t.Fatalf("InspectPackage: %v", err)
	}
	if info.Name != "demo" || info.Version != "1.2.3" || info.AppVersion != "4.5" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if len(info.Dependencies) != 1 || !IsDependencyVendored(info.Dependencies[0], info.Vendored) {
		t.Fatalf("redis should be vendored: deps=%+v vendored=%v", info.Dependencies, info.Vendored)
	}
}

func TestInspectPackageRejectsUnsafeArchives(t *testing.T) {
	cases := map[string]map[string]string{
		"traversal":     {"demo/Chart.yaml": sampleChartYAML, "../evil": "x"},
		"absolute":      {"/demo/Chart.yaml": sampleChartYAML},
		"two roots":     {"demo/Chart.yaml": sampleChartYAML, "other/Chart.yaml": sampleChartYAML},
		"no Chart.yaml": {"demo/values.yaml": "a: 1"},
		"bad version":   {"demo/Chart.yaml": "apiVersion: v2\nname: demo\nversion: latest\n"},
		"bad name":      {"demo/Chart.yaml": "apiVersion: v2\nname: Demo App\nversion: 1.0.0\n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := InspectPackage(tarball(t, files)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	if _, err := InspectPackage([]byte("not gzip")); err == nil {
		t.Fatal("expected an error for non-gzip data")
	}
}

func TestPackageFilesIsDeterministicAndInspectable(t *testing.T) {
	files := map[string][]byte{
		"Chart.yaml":             []byte(sampleChartYAML),
		"templates/service.yaml": []byte("kind: Service\n"),
		"values.yaml":            []byte("a: 1\n"),
	}
	first, err := PackageFiles("demo", files)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := PackageFiles("demo", files)
	if Digest(first) != Digest(second) {
		t.Fatal("packaging the same files twice must give the same digest")
	}
	info, err := InspectPackage(first)
	if err != nil {
		t.Fatalf("packaged chart is not valid: %v", err)
	}
	if info.Name != "demo" {
		t.Fatalf("unexpected name %q", info.Name)
	}
}

func TestHelmIgnore(t *testing.T) {
	ignore := ParseHelmIgnore("# comment\n.git/\n*.tmp\n/ci\ndocs/*.md\n!docs/keep.md\n")
	cases := map[string]bool{
		".git/config":        true,
		"templates/a.tmp":    true,
		"ci/values.yaml":     true,
		"docs/readme.md":     true,
		"docs/keep.md":       false,
		"templates/svc.yaml": false,
		"values.yaml":        false,
	}
	for file, want := range cases {
		if got := ignore.Ignored(file); got != want {
			t.Errorf("Ignored(%q) = %v, want %v", file, got, want)
		}
	}
}

func TestBuildIndexUsesAliasAndAbsoluteURLs(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	charts := []ChartWithVersions{{
		Chart: models.HelmChart{Name: "demo-alias"},
		Versions: []models.HelmChartVersion{
			{Version: "1.0.0", Digest: "abc", CreatedAt: created, Metadata: map[string]any{"name": "demo", "apiVersion": "v2", "icon": "https://x/icon.png"}},
			{Version: "1.10.0", Digest: "def", CreatedAt: created, Metadata: map[string]any{"name": "demo"}},
		},
	}}
	data, err := BuildIndex(charts, "https://apps.example.com/api/v1/helm", created)
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		APIVersion string                      `yaml:"apiVersion"`
		Entries    map[string][]map[string]any `yaml:"entries"`
	}
	if err := yaml.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	entries := index.Entries["demo-alias"]
	if index.APIVersion != "v1" || len(entries) != 2 {
		t.Fatalf("unexpected index:\n%s", data)
	}
	if entries[0]["version"] != "1.10.0" {
		t.Fatalf("versions must be sorted newest first by SemVer, got %v", entries[0]["version"])
	}
	if entries[0]["name"] != "demo-alias" {
		t.Fatalf("index name must be the alias, got %v", entries[0]["name"])
	}
	urls := entries[1]["urls"].([]any)
	if urls[0] != "https://apps.example.com/api/v1/helm/charts/demo-alias/demo-alias-1.0.0.tgz" {
		t.Fatalf("unexpected url %v", urls[0])
	}
	if !strings.Contains(string(data), "icon: https://x/icon.png") {
		t.Fatal("chart metadata must be kept in the index")
	}
}

func TestVersionFilter(t *testing.T) {
	filter := VersionFilter{Constraint: ">=2.0.0"}
	constraint, err := filter.compile()
	if err != nil {
		t.Fatal(err)
	}
	check := func(version string) bool {
		parsed, err := semver.NewVersion(version)
		if err != nil {
			t.Fatal(err)
		}
		return filter.accepts(constraint, parsed)
	}
	if check("1.9.0") || !check("2.1.0") || check("2.2.0-rc.1") {
		t.Fatal("unexpected filter result without pre-releases")
	}
	filter.IncludePrerelease = true
	if !check("2.2.0-rc.1") {
		t.Fatal("pre-release should be accepted when included")
	}
	if _, err := ParseConstraint(">=> nonsense"); err == nil {
		t.Fatal("invalid constraint should fail")
	}
}

func TestParseUpstreamRef(t *testing.T) {
	ref, err := ParseUpstreamRef("oci://ghcr.io/org/charts/app", "")
	if err != nil || ref.Kind != "oci" || ref.Registry != "ghcr.io" || ref.Repository != "org/charts/app" || ref.ChartName() != "app" {
		t.Fatalf("unexpected oci ref %+v %v", ref, err)
	}
	ref, err = ParseUpstreamRef("oci://registry-1.docker.io/bitnamicharts", "nginx")
	if err != nil || ref.Repository != "bitnamicharts/nginx" {
		t.Fatalf("chart name should be appended: %+v %v", ref, err)
	}
	ref, err = ParseUpstreamRef("https://charts.example.com/", "app")
	if err != nil || ref.Kind != "http" || ref.RepoURL != "https://charts.example.com" || ref.ChartName() != "app" {
		t.Fatalf("unexpected http ref %+v %v", ref, err)
	}
	for _, bad := range [][2]string{{"oci://ghcr.io/org/app:1.0.0", ""}, {"https://charts.example.com", ""}, {"ftp://x", "a"}, {"oci://ghcr.io", ""}} {
		if _, err := ParseUpstreamRef(bad[0], bad[1]); err == nil {
			t.Errorf("expected error for %v", bad)
		}
	}
}
