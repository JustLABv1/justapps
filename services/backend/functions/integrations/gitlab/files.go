package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"justapps-backend/config"
	"justapps-backend/pkg/models"

	log "github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
)

// maxTreePages bounds directory listings (100 entries per page on GitLab).
const maxTreePages = 50

// RepositoryFileReader reads whole directories from a linked repository. It
// is used to package Helm charts that live in the repository.
type RepositoryFileReader interface {
	// ListFiles returns the paths of all files below dir (recursively),
	// relative to the repository root.
	ListFiles(ctx context.Context, projectPath, branch, dir string) ([]string, error)
	ReadFile(ctx context.Context, projectPath, branch, filePath string) ([]byte, error)
}

// ProviderConfig converts a provider runtime into the adapter configuration.
func ProviderConfig(provider ProviderRuntime) config.RepositoryProviderConf {
	return config.RepositoryProviderConf{
		Key:                provider.Key,
		Type:               provider.Type,
		Label:              provider.Label,
		BaseURL:            provider.BaseURL,
		Token:              provider.Token,
		Enabled:            provider.Enabled,
		NamespaceAllowlist: provider.NamespaceAllowlist,
		TimeoutSeconds:     provider.TimeoutSeconds,
	}
}

// NewFileReader returns the reader for the provider's type.
func NewFileReader(provider ProviderRuntime) RepositoryFileReader {
	switch NormalizeProviderType(provider.Type) {
	case "github":
		return NewGitHubClient(ProviderConfig(provider))
	default:
		return NewClient(ProviderConfig(provider))
	}
}

// PostSyncHook runs after a successful repository sync of an app.
type PostSyncHook func(ctx context.Context, db *bun.DB, provider ProviderRuntime, link models.GitLabAppLink)

var postSyncHooks []PostSyncHook

// RegisterPostSyncHook adds a hook that runs after every successful sync. It
// lets other packages (Helm chart packaging) react to syncs without an import
// cycle. Call it during startup only.
func RegisterPostSyncHook(hook PostSyncHook) {
	postSyncHooks = append(postSyncHooks, hook)
}

func runPostSyncHooks(ctx context.Context, db *bun.DB, provider ProviderRuntime, link models.GitLabAppLink) {
	for _, hook := range postSyncHooks {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					log.WithField("appId", link.AppID).Errorf("post-sync hook panicked: %v", recovered)
				}
			}()
			hook(ctx, db, provider, link)
		}()
	}
}

func (client *Client) ListFiles(ctx context.Context, projectPath, branch, dir string) ([]string, error) {
	projectPath = NormalizeProjectPath(projectPath)
	dir = strings.Trim(strings.TrimSpace(dir), "/")
	files := make([]string, 0)
	for page := 1; page <= maxTreePages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		query := url.Values{}
		if strings.TrimSpace(branch) != "" {
			query.Set("ref", branch)
		}
		if dir != "" {
			query.Set("path", dir)
		}
		query.Set("recursive", "true")
		query.Set("per_page", "100")
		query.Set("page", strconv.Itoa(page))

		var entries []treeEntry
		if err := client.getJSON(path.Join("projects", url.PathEscape(projectPath), "repository", "tree"), &entries, query); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Type == "blob" {
				files = append(files, entry.Path)
			}
		}
		if len(entries) < 100 {
			return files, nil
		}
	}
	return nil, fmt.Errorf("das Verzeichnis %s enthält zu viele Dateien", dir)
}

func (client *Client) ReadFile(ctx context.Context, projectPath, branch, filePath string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	content, err := client.getFile(NormalizeProjectPath(projectPath), branch, filePath)
	if err != nil {
		return nil, err
	}
	return []byte(content), nil
}

type githubTreeResponse struct {
	Tree []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	} `json:"tree"`
	Truncated bool `json:"truncated"`
}

func (client *GitHubClient) ListFiles(ctx context.Context, projectPath, branch, dir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, repo, ok := splitOwnerRepo(NormalizeProjectPath(projectPath))
	if !ok {
		return nil, fmt.Errorf("github project path must be in 'owner/repo' format, got %q", projectPath)
	}
	ref := strings.TrimSpace(branch)
	if ref == "" {
		ref = "HEAD"
	}
	var response githubTreeResponse
	endpoint := path.Join("repos", url.PathEscape(owner), url.PathEscape(repo), "git", "trees", url.PathEscape(ref))
	if err := client.getJSON(endpoint, &response, url.Values{"recursive": []string{"1"}}); err != nil {
		return nil, err
	}
	if response.Truncated {
		return nil, fmt.Errorf("das Repository ist zu groß, um es über die GitHub-API zu lesen")
	}
	prefix := strings.Trim(strings.TrimSpace(dir), "/")
	if prefix != "" {
		prefix += "/"
	}
	files := make([]string, 0)
	for _, entry := range response.Tree {
		if entry.Type == "blob" && strings.HasPrefix(entry.Path, prefix) {
			files = append(files, entry.Path)
		}
	}
	return files, nil
}

func (client *GitHubClient) ReadFile(ctx context.Context, projectPath, branch, filePath string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	content, err := client.getFile(NormalizeProjectPath(projectPath), branch, filePath)
	if err != nil {
		return nil, err
	}
	return []byte(content), nil
}

// IsNotFound reports whether err is a provider 404.
func IsNotFound(err error) bool {
	apiErr, ok := err.(*APIError)
	return ok && apiErr.StatusCode == http.StatusNotFound
}
