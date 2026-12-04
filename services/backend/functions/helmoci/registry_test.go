package helmoci

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memoryStore struct {
	mu       sync.Mutex
	artifact Artifact
}

func (s *memoryStore) Manifest(_ context.Context, ref string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.artifact.Manifest) > 0 && (ref == Digest(s.artifact.Manifest) || ref == strings.ReplaceAll(s.artifact.Info.Version, "+", "_")) {
		return s.artifact.Manifest, nil
	}
	return nil, ErrNotFound
}
func (s *memoryStore) Blob(_ context.Context, digest string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range [][]byte{s.artifact.Config, s.artifact.Chart, s.artifact.Provenance} {
		if len(b) > 0 && Digest(b) == digest {
			return b, nil
		}
	}
	return nil, ErrNotFound
}
func (s *memoryStore) Tags(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.artifact.Manifest) == 0 {
		return []string{}, nil
	}
	return []string{strings.ReplaceAll(s.artifact.Info.Version, "+", "_")}, nil
}
func (s *memoryStore) Publish(_ context.Context, a Artifact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.artifact.Manifest) > 0 && !bytes.Equal(a.Manifest, s.artifact.Manifest) {
		return fmt.Errorf("immutable version")
	}
	s.artifact = a
	return nil
}
func testChart(t *testing.T, version string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for name, data := range map[string]string{"Chart.yaml": "apiVersion: v2\nname: demo\nversion: " + version + "\n", "values.yaml": "replicas: 1\n", "templates/config.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\n"} {
		if err := tw.WriteHeader(&tar.Header{Name: "demo/" + name, Mode: 0o644, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
func request(r Registry, method, path string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(body)))
	return w
}
func uploadBlob(t *testing.T, r Registry, body []byte) string {
	t.Helper()
	w := request(r, "POST", "/v2/apps/test/demo/blobs/uploads/", nil)
	if w.Code != 202 {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	location := w.Header().Get("Location")
	half := len(body) / 2
	w = request(r, "PATCH", location, body[:half])
	if w.Code != 202 {
		t.Fatalf("chunk: %d %s", w.Code, w.Body)
	}
	w = request(r, "PUT", location+"?digest="+Digest(body), body[half:])
	if w.Code != 201 {
		t.Fatalf("finish: %d %s", w.Code, w.Body)
	}
	return Digest(body)
}
func TestRegistryPushPullAndIsolation(t *testing.T) {
	store := &memoryStore{}
	r := Registry{Store: store, Root: t.TempDir(), MaxBytes: 1024 * 1024, StagingAccess: true}
	chart := testChart(t, "1.2.3+build.1")
	config := []byte(`{"name":"demo","version":"1.2.3+build.1"}`)
	cd := uploadBlob(t, r, chart)
	cf := uploadBlob(t, r, config)
	m := Manifest{SchemaVersion: 2, MediaType: ManifestType, Config: Descriptor{ConfigType, cf, int64(len(config))}, Layers: []Descriptor{{ChartType, cd, int64(len(chart))}}}
	raw, _ := json.Marshal(m)
	// Uploaded layers are private until the manifest is committed.
	public := r
	public.StagingAccess = false
	if w := request(public, "GET", "/v2/apps/test/demo/blobs/"+cd, nil); w.Code != 404 {
		t.Fatalf("staging leaked: %d", w.Code)
	}
	otherRepo := request(r, "GET", "/v2/apps/other/demo/blobs/"+cd, nil)
	if otherRepo.Code != 404 {
		t.Fatalf("cross-repo staging leaked: %d", otherRepo.Code)
	}
	if w := request(r, "PUT", "/v2/apps/test/demo/manifests/9.9.9", raw); w.Code != 400 {
		t.Fatalf("wrong version accepted: %d", w.Code)
	}
	w := request(r, "PUT", "/v2/apps/test/demo/manifests/1.2.3_build.1", raw)
	if w.Code != 201 {
		t.Fatalf("manifest: %d %s", w.Code, w.Body)
	}
	for _, ref := range []string{"1.2.3_build.1", Digest(raw)} {
		w = request(public, "GET", "/v2/apps/test/demo/manifests/"+ref, nil)
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), raw) {
			t.Fatalf("manifest pull: %d %s", w.Code, w.Body)
		}
	}
	w = request(public, "GET", "/v2/apps/test/demo/blobs/"+cd, nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), chart) {
		t.Fatalf("blob pull: %d", w.Code)
	}
	w = request(public, "HEAD", "/v2/apps/test/demo/blobs/"+cd, nil)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Docker-Content-Digest") != cd {
		t.Fatal("invalid HEAD response")
	}
	w = request(public, "GET", "/v2/apps/test/demo/tags/list", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "1.2.3_build.1") {
		t.Fatal(w.Body.String())
	}
}
func TestRegistryRejectsBadUploads(t *testing.T) {
	r := Registry{Store: &memoryStore{}, Root: t.TempDir(), MaxBytes: 4, StagingAccess: true}
	w := request(r, "POST", "/v2/apps/test/demo/blobs/uploads/", nil)
	location := w.Header().Get("Location")
	req := httptest.NewRequest("PATCH", location, strings.NewReader("x"))
	req.Header.Set("Content-Range", "5-5")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 416 {
		t.Fatal(w.Code)
	}
	w = request(r, "PUT", location+"?digest="+Digest([]byte("wrong")), []byte("abc"))
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	w = request(r, "PATCH", location, []byte("12345"))
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/v2/apps/a/../demo/blobs/abc", "/v2/apps/a/demo/blobs/uploads/../../secret", "/v2/apps/a/demo/blobs/not-a-digest"} {
		w = request(r, "GET", path, nil)
		if w.Code < 400 {
			t.Fatalf("unsafe path accepted: %s", path)
		}
	}
}

// Uses a real Helm binary against the protocol with an in-memory publishing
// adapter. No external registry, Kubernetes cluster or user credentials needed.
func TestHelmCLI(t *testing.T) {
	for _, namespace := range []string{"apps/test", "charts", "spaces/00000000-0000-0000-0000-000000000001/charts"} {
		t.Run(namespace, func(t *testing.T) { testHelmCLI(t, namespace) })
	}
}

func testHelmCLI(t *testing.T, namespace string) {
	helmName := os.Getenv("HELM_TEST_BINARY")
	if helmName == "" {
		helmName = "helm"
	}
	helm, err := exec.LookPath(helmName)
	if err != nil {
		t.Skip("helm CLI not installed")
	}
	store := &memoryStore{}
	r := Registry{Store: store, Root: t.TempDir(), MaxBytes: 1024 * 1024, StagingAccess: true}
	var public atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		user, password, ok := req.BasicAuth()
		anonymousRead := public.Load() && req.URL.Path != "/v2/" && (req.Method == "GET" || req.Method == "HEAD")
		if !anonymousRead && (!ok || user != "test" || password != "test-token") {
			w.Header().Set("WWW-Authenticate", `Basic realm="JustApps Helm"`)
			Error(w, 401, "UNAUTHORIZED", "login required")
			return
		}
		if req.URL.Path == "/v2/" {
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(200)
			return
		}

		handler := r
		handler.StagingAccess = !anonymousRead
		handler.ServeHTTP(w, req)
	}))
	defer server.Close()
	dir := t.TempDir()
	registryConfig := filepath.Join(dir, "registry.json")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(helm, append(args, "--registry-config", registryConfig)...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader("test-token\n")
		cmd.Env = append(os.Environ(), "HELM_CACHE_HOME="+filepath.Join(dir, "cache"), "HELM_CONFIG_HOME="+filepath.Join(dir, "config"), "HELM_DATA_HOME="+filepath.Join(dir, "data"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("helm %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	host := strings.TrimPrefix(server.URL, "http://")
	run("registry", "login", host, "--username", "test", "--password-stdin", "--plain-http")
	chart := testChart(t, "1.2.3+build.1")
	packagePath := filepath.Join(dir, "demo-1.2.3+build.1.tgz")
	if err := os.WriteFile(packagePath, chart, 0o600); err != nil {
		t.Fatal(err)
	}
	provenance := []byte("test provenance file; transferred without verification")
	if err := os.WriteFile(packagePath+".prov", provenance, 0o600); err != nil {
		t.Fatal(err)
	}
	run("push", packagePath, "oci://"+host+"/"+namespace, "--plain-http")
	pullDir := filepath.Join(dir, "pull")
	if err := os.Mkdir(pullDir, 0o700); err != nil {
		t.Fatal(err)
	}
	run("pull", "oci://"+host+"/"+namespace+"/demo", "--version", "1.2.3+build.1", "--destination", pullDir, "--prov", "--plain-http")
	actual, err := os.ReadFile(filepath.Join(pullDir, "demo-1.2.3+build.1.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(chart, actual) {
		t.Fatal("pulled chart differs from pushed chart")
	}
	actualProvenance, err := os.ReadFile(filepath.Join(pullDir, "demo-1.2.3+build.1.tgz.prov"))
	if err != nil || !bytes.Equal(actualProvenance, provenance) {
		t.Fatalf("provenance round trip: %v", err)
	}
	run("show", "values", "oci://"+host+"/"+namespace+"/demo", "--version", "1.2.3+build.1", "--plain-http")
	// Public pulls must work without saved credentials, even when /v2/ itself
	// challenges login requests (as the production adapter does).
	public.Store(true)
	registryConfig = filepath.Join(dir, "anonymous-registry.json")
	run("show", "values", "oci://"+host+"/"+namespace+"/demo", "--version", "1.2.3+build.1", "--plain-http")
}

func TestStagingQuotaAndExpiry(t *testing.T) {
	r := Registry{Store: &memoryStore{}, Root: t.TempDir(), MaxBytes: 4, StagingAccess: true}
	var first string
	for i := 0; i < 64; i++ {
		w := request(r, "POST", "/v2/apps/test/demo/blobs/uploads/", nil)
		if w.Code != 202 {
			t.Fatalf("upload %d: %d %s", i, w.Code, w.Body)
		}
		if i == 0 {
			first = w.Header().Get("Location")
		}
	}
	// New chart names cannot bypass the per-app staging quota.
	if w := request(r, "POST", "/v2/apps/test/other-chart/blobs/uploads/", nil); w.Code != 429 {
		t.Fatalf("quota bypass: %d", w.Code)
	}
	if w := request(r, "POST", "/v2/apps/other-app/demo/blobs/uploads/", nil); w.Code != 202 {
		t.Fatalf("quota leaked to another app: %d", w.Code)
	}
	_, _, id, _ := Route(first)
	file := filepath.Join(r.directory("apps/test/demo"), id+".upload")
	expired := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(file, expired, expired); err != nil {
		t.Fatal(err)
	}
	if err := CleanupStaging(r.Root); err != nil {
		t.Fatal(err)
	}
	if w := request(r, "GET", first, nil); w.Code != 404 {
		t.Fatalf("expired session still exists: %d", w.Code)
	}
	if w := request(r, "POST", "/v2/apps/test/other-chart/blobs/uploads/", nil); w.Code != 202 {
		t.Fatalf("expired quota not reclaimed: %d", w.Code)
	}
}
