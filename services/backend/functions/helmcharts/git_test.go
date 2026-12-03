package helmcharts

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gitlabsync "justapps-backend/functions/integrations/gitlab"
	"justapps-backend/pkg/models"
)

// fakeGitHub serves a repository through the GitHub Enterprise REST API
// (trees and contents endpoints).
func fakeGitHub(t *testing.T, repoFiles map[string]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/api/v3/repos/acme/shop/"
		switch {
		case r.URL.Path == prefix+"git/trees/HEAD":
			tree := []map[string]string{}
			for name := range repoFiles {
				tree = append(tree, map[string]string{"path": name, "type": "blob"})
			}
			json.NewEncoder(w).Encode(map[string]any{"tree": tree, "truncated": false})
		case strings.HasPrefix(r.URL.Path, prefix+"contents/"):
			name := strings.TrimPrefix(r.URL.Path, prefix+"contents/")
			content, ok := repoFiles[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"type": "file", "path": name, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestBuildGitChartPackage(t *testing.T) {
	redis := chartPackage(t, "redis", "17.2.0")
	charts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml":
			fmt.Fprintf(w, "apiVersion: v1\nentries:\n  redis:\n    - name: redis\n      version: 17.2.0\n      digest: %s\n      urls: [redis-17.2.0.tgz]\n", Digest(redis))
		case "/redis-17.2.0.tgz":
			w.Write(redis)
		default:
			http.NotFound(w, r)
		}
	}))
	defer charts.Close()

	github := fakeGitHub(t, map[string]string{
		"README.md":                   "# shop",
		"deploy/shop/Chart.yaml":      fmt.Sprintf("apiVersion: v2\nname: shop\nversion: 2.0.0\ndependencies:\n  - name: redis\n    version: ~17.2\n    repository: %s\n  - name: common\n    version: 0.1.0\n    repository: file://../common\n  - name: missing\n    version: 1.0.0\n    repository: oci://localhost:1/none\n", charts.URL),
		"deploy/shop/values.yaml":     "replicas: 2\n",
		"deploy/shop/templates/a.yml": "kind: ConfigMap\n",
		"deploy/shop/.helmignore":     "*.bak\nci/\n",
		"deploy/shop/old.bak":         "ignored",
		"deploy/shop/ci/test.yaml":    "ignored",
		"deploy/common/Chart.yaml":    "apiVersion: v2\nname: common\nversion: 0.1.0\ntype: library\n",
	})
	defer github.Close()

	reader := gitlabsync.NewFileReader(gitlabsync.ProviderRuntime{Type: "github", BaseURL: github.URL, Token: "x"})
	link := models.GitLabAppLink{ProjectPath: "acme/shop"}
	data, info, warnings, err := BuildGitChartPackage(context.Background(), reader, link, "deploy/shop/", NewUpstreamClientWithAuth(charts.Client(), "", ""))
	if err != nil {
		t.Fatalf("BuildGitChartPackage: %v", err)
	}
	if info.Name != "shop" || info.Version != "2.0.0" {
		t.Fatalf("unexpected chart %+v", info)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "missing") {
		t.Fatalf("expected one warning for the unreachable dependency, got %v", warnings)
	}

	files, err := readArchive(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"shop/Chart.yaml", "shop/values.yaml", "shop/templates/a.yml", "shop/charts/redis-17.2.0.tgz", "shop/charts/common/Chart.yaml"} {
		if _, ok := files[want]; !ok {
			t.Errorf("package is missing %s", want)
		}
	}
	for _, unwanted := range []string{"shop/old.bak", "shop/ci/test.yaml", "shop/.helmignore", "shop/README.md"} {
		if _, ok := files[unwanted]; ok {
			t.Errorf("package must not contain %s", unwanted)
		}
	}

	if _, _, _, err := BuildGitChartPackage(context.Background(), reader, link, "deploy/nothing", nil); err == nil {
		t.Fatal("a missing directory must fail")
	}
}
