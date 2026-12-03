package helmcharts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"
)

const (
	maxUpstreamIndexBytes   = 64 * 1024 * 1024
	maxUpstreamPackageBytes = 100 * 1024 * 1024
	maxUpstreamMetaBytes    = 4 * 1024 * 1024
	// maxNewVersionsPerRefresh bounds how many versions one refresh inspects in
	// detail (an OCI version costs two requests).
	maxNewVersionsPerRefresh = 50

	ociManifestMediaType    = "application/vnd.oci.image.manifest.v1+json"
	helmChartLayerMediaType = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
	helmLegacyLayerType     = "application/tar+gzip"
)

// UpstreamRef is a parsed upstream chart location.
type UpstreamRef struct {
	// Kind is "oci" or "http".
	Kind string
	// OCI: registry host and repository path (including the chart name).
	Registry   string
	Repository string
	// HTTP: repository base URL and chart name.
	RepoURL string
	Chart   string
}

// ChartName returns the upstream chart's name.
func (ref UpstreamRef) ChartName() string {
	if ref.Kind == "oci" {
		parts := strings.Split(ref.Repository, "/")
		return parts[len(parts)-1]
	}
	return ref.Chart
}

// ParseUpstreamRef parses "oci://registry/path/chart" or an http(s) chart
// repository URL plus a chart name.
func ParseUpstreamRef(reference, chart string) (UpstreamRef, error) {
	reference = strings.TrimSpace(reference)
	chart = strings.TrimSpace(chart)
	switch {
	case strings.HasPrefix(reference, "oci://"):
		rest := strings.Trim(strings.TrimPrefix(reference, "oci://"), "/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return UpstreamRef{}, errors.New("OCI-Referenz muss die Form oci://registry/pfad/chart haben")
		}
		repository := parts[1]
		if strings.ContainsAny(repository, "@:") {
			return UpstreamRef{}, errors.New("die OCI-Referenz darf keinen Tag oder Digest enthalten; Versionen werden automatisch gelesen")
		}
		if chart != "" && !strings.HasSuffix(repository, "/"+chart) && repository != chart {
			repository = repository + "/" + chart
		}
		return UpstreamRef{Kind: "oci", Registry: strings.ToLower(parts[0]), Repository: repository}, nil
	case strings.HasPrefix(reference, "https://"), strings.HasPrefix(reference, "http://"):
		parsed, err := url.Parse(reference)
		if err != nil || parsed.Host == "" {
			return UpstreamRef{}, errors.New("ungültige Repository-URL")
		}
		if chart == "" {
			return UpstreamRef{}, errors.New("für ein klassisches Helm-Repository wird der Chart-Name benötigt")
		}
		return UpstreamRef{Kind: "http", RepoURL: strings.TrimRight(reference, "/"), Chart: chart}, nil
	default:
		return UpstreamRef{}, errors.New("die Upstream-Referenz muss mit oci://, https:// oder http:// beginnen")
	}
}

// UpstreamVersion is one chart version found upstream.
type UpstreamVersion struct {
	Version     string
	AppVersion  string
	Description string
	Digest      string
	Size        int64
	// URL is the download location: an absolute http(s) URL, or for OCI
	// "oci://registry/repository@sha256:<layer digest>".
	URL      string
	Metadata map[string]any
	Created  time.Time
}

// VersionFilter selects which upstream versions JustApps mirrors.
type VersionFilter struct {
	Constraint        string
	IncludePrerelease bool
}

func (filter VersionFilter) compile() (*semver.Constraints, error) {
	return ParseConstraint(filter.Constraint)
}

// ParseConstraint parses a SemVer constraint such as ">=2.0.0 <3"; an empty
// constraint matches everything and returns nil.
func ParseConstraint(value string) (*semver.Constraints, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	constraint, err := semver.NewConstraint(value)
	if err != nil {
		return nil, fmt.Errorf("ungültige Versions-Einschränkung %q: %w", value, err)
	}
	return constraint, nil
}

func (filter VersionFilter) accepts(constraint *semver.Constraints, version *semver.Version) bool {
	if version.Prerelease() != "" && !filter.IncludePrerelease {
		return false
	}
	if constraint == nil {
		return true
	}
	if version.Prerelease() != "" {
		// Constraints ignore pre-releases unless they name one; compare the
		// release part so "1.2.0-rc.1" counts for ">=1.0.0".
		release, err := version.SetPrerelease("")
		if err == nil {
			return constraint.Check(&release)
		}
	}
	return constraint.Check(version)
}

// UpstreamClient talks to OCI registries and classic Helm repositories.
type UpstreamClient struct {
	http     *http.Client
	username string
	password string
	tokens   map[string]string
}

func NewUpstreamClientWithAuth(client *http.Client, username, password string) *UpstreamClient {
	return &UpstreamClient{http: client, username: username, password: password, tokens: map[string]string{}}
}

// ListVersions returns the versions matching the filter, newest first. Known
// versions are returned without fetching their details again (only Version is
// set for them).
func (client *UpstreamClient) ListVersions(ctx context.Context, ref UpstreamRef, filter VersionFilter, known map[string]bool) ([]UpstreamVersion, []string, error) {
	constraint, err := filter.compile()
	if err != nil {
		return nil, nil, err
	}
	if ref.Kind == "oci" {
		return client.listOCIVersions(ctx, ref, filter, constraint, known)
	}
	return client.listHTTPVersions(ctx, ref, filter, constraint)
}

func (client *UpstreamClient) listHTTPVersions(ctx context.Context, ref UpstreamRef, filter VersionFilter, constraint *semver.Constraints) ([]UpstreamVersion, []string, error) {
	indexURL := ref.RepoURL + "/index.yaml"
	body, err := client.get(ctx, indexURL, "", maxUpstreamIndexBytes, "")
	if err != nil {
		return nil, nil, fmt.Errorf("index.yaml von %s konnte nicht geladen werden: %w", ref.RepoURL, err)
	}
	var index struct {
		Entries map[string][]map[string]any `yaml:"entries"`
	}
	if err := yaml.Unmarshal(body, &index); err != nil {
		return nil, nil, fmt.Errorf("index.yaml von %s ist ungültig: %w", ref.RepoURL, err)
	}
	entries, ok := index.Entries[ref.Chart]
	if !ok {
		return nil, nil, fmt.Errorf("Chart %q ist im Repository %s nicht vorhanden", ref.Chart, ref.RepoURL)
	}
	base, _ := url.Parse(ref.RepoURL + "/")
	versions := make([]UpstreamVersion, 0, len(entries))
	for _, entry := range entries {
		entry = normalizeYAMLMap(entry).(map[string]any)
		rawVersion := stringField(entry, "version")
		parsed, err := semver.NewVersion(rawVersion)
		if err != nil || !filter.accepts(constraint, parsed) {
			continue
		}
		downloadURL := ""
		if urls, ok := entry["urls"].([]any); ok && len(urls) > 0 {
			if resolved, err := base.Parse(fmt.Sprint(urls[0])); err == nil {
				downloadURL = resolved.String()
			}
		}
		if downloadURL == "" {
			continue
		}
		metadata := map[string]any{}
		for key, value := range entry {
			switch key {
			case "urls", "digest", "created", "removed":
				continue
			}
			metadata[key] = value
		}
		created, _ := time.Parse(time.RFC3339Nano, stringField(entry, "created"))
		versions = append(versions, UpstreamVersion{
			Version:     rawVersion,
			AppVersion:  stringField(entry, "appVersion"),
			Description: stringField(entry, "description"),
			Digest:      strings.TrimPrefix(stringField(entry, "digest"), "sha256:"),
			URL:         downloadURL,
			Metadata:    metadata,
			Created:     created,
		})
	}
	sortVersionsDesc(versions)
	return versions, nil, nil
}

func (client *UpstreamClient) listOCIVersions(ctx context.Context, ref UpstreamRef, filter VersionFilter, constraint *semver.Constraints, known map[string]bool) ([]UpstreamVersion, []string, error) {
	tags, err := client.listOCITags(ctx, ref)
	if err != nil {
		return nil, nil, err
	}

	candidates := make([]UpstreamVersion, 0, len(tags))
	for _, tag := range tags {
		// Helm stores "+" (build metadata) as "_" in OCI tags.
		version := strings.ReplaceAll(tag, "_", "+")
		parsed, err := semver.NewVersion(version)
		if err != nil || !filter.accepts(constraint, parsed) {
			continue
		}
		candidates = append(candidates, UpstreamVersion{Version: version})
	}
	sortVersionsDesc(candidates)

	var warnings []string
	detailed := 0
	result := make([]UpstreamVersion, 0, len(candidates))
	for _, candidate := range candidates {
		if known[candidate.Version] {
			result = append(result, candidate)
			continue
		}
		if detailed >= maxNewVersionsPerRefresh {
			warnings = append(warnings, fmt.Sprintf("Es wurden nur die %d neuesten neuen Versionen übernommen; ältere folgen beim nächsten Abgleich nicht automatisch. Grenzen Sie die Versionen mit einer Einschränkung ein.", maxNewVersionsPerRefresh))
			break
		}
		detailed++
		version, err := client.inspectOCIVersion(ctx, ref, candidate.Version)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Version %s: %v", candidate.Version, err))
			continue
		}
		result = append(result, version)
	}
	return result, warnings, nil
}

var linkNextPattern = regexp.MustCompile(`<([^>]+)>;\s*rel="?next"?`)

func (client *UpstreamClient) listOCITags(ctx context.Context, ref UpstreamRef) ([]string, error) {
	scope := "repository:" + ref.Repository + ":pull"
	next := fmt.Sprintf("https://%s/v2/%s/tags/list?n=1000", ref.Registry, ref.Repository)
	var tags []string
	for page := 0; next != "" && page < 50; page++ {
		res, err := client.do(ctx, http.MethodGet, next, "", scope)
		if err != nil {
			return nil, fmt.Errorf("Tags von %s/%s konnten nicht gelesen werden: %w", ref.Registry, ref.Repository, err)
		}
		body, err := readLimited(res, maxUpstreamMetaBytes)
		if err != nil {
			return nil, err
		}
		var response struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("Tag-Liste ist ungültig: %w", err)
		}
		tags = append(tags, response.Tags...)

		next = ""
		if match := linkNextPattern.FindStringSubmatch(res.Header.Get("Link")); len(match) == 2 {
			base, _ := url.Parse(fmt.Sprintf("https://%s/", ref.Registry))
			if resolved, err := base.Parse(match[1]); err == nil {
				next = resolved.String()
			}
		}
	}
	return tags, nil
}

type ociDescriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

func (client *UpstreamClient) inspectOCIVersion(ctx context.Context, ref UpstreamRef, version string) (UpstreamVersion, error) {
	scope := "repository:" + ref.Repository + ":pull"
	tag := strings.ReplaceAll(version, "+", "_")
	manifestURL := fmt.Sprintf("https://%s/v2/%s/manifests/%s", ref.Registry, ref.Repository, url.PathEscape(tag))
	res, err := client.do(ctx, http.MethodGet, manifestURL, ociManifestMediaType, scope)
	if err != nil {
		return UpstreamVersion{}, fmt.Errorf("Manifest nicht lesbar: %w", err)
	}
	body, err := readLimited(res, maxUpstreamMetaBytes)
	if err != nil {
		return UpstreamVersion{}, err
	}
	var manifest struct {
		Config ociDescriptor   `json:"config"`
		Layers []ociDescriptor `json:"layers"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return UpstreamVersion{}, fmt.Errorf("Manifest ist ungültig: %w", err)
	}
	var layer *ociDescriptor
	for index := range manifest.Layers {
		mediaType := manifest.Layers[index].MediaType
		if mediaType == helmChartLayerMediaType || mediaType == helmLegacyLayerType {
			layer = &manifest.Layers[index]
			break
		}
	}
	if layer == nil {
		return UpstreamVersion{}, errors.New("das Artefakt ist kein Helm-Chart")
	}

	metadata := map[string]any{}
	if manifest.Config.Digest != "" {
		blobURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", ref.Registry, ref.Repository, manifest.Config.Digest)
		res, err := client.do(ctx, http.MethodGet, blobURL, "", scope)
		if err == nil {
			if configBody, readErr := readLimited(res, maxUpstreamMetaBytes); readErr == nil {
				_ = json.Unmarshal(configBody, &metadata)
			}
		}
	}

	return UpstreamVersion{
		Version:     version,
		AppVersion:  stringField(metadata, "appVersion"),
		Description: stringField(metadata, "description"),
		Digest:      strings.TrimPrefix(layer.Digest, "sha256:"),
		Size:        layer.Size,
		URL:         fmt.Sprintf("oci://%s/%s@%s", ref.Registry, ref.Repository, layer.Digest),
		Metadata:    metadata,
	}, nil
}

// Download fetches a chart package and verifies its sha256 digest when one is
// known.
func (client *UpstreamClient) Download(ctx context.Context, location, expectedDigest string) ([]byte, error) {
	var body []byte
	var err error
	if strings.HasPrefix(location, "oci://") {
		rest := strings.TrimPrefix(location, "oci://")
		at := strings.LastIndex(rest, "@")
		slash := strings.Index(rest, "/")
		if at < 0 || slash < 0 || slash > at {
			return nil, fmt.Errorf("ungültige OCI-Adresse %q", location)
		}
		registry, repository, digest := rest[:slash], rest[slash+1:at], rest[at+1:]
		blobURL := fmt.Sprintf("https://%s/v2/%s/blobs/%s", registry, repository, digest)
		body, err = client.get(ctx, blobURL, "", maxUpstreamPackageBytes, "repository:"+repository+":pull")
	} else {
		body, err = client.get(ctx, location, "", maxUpstreamPackageBytes, "")
	}
	if err != nil {
		return nil, err
	}
	if expectedDigest != "" && Digest(body) != strings.TrimPrefix(expectedDigest, "sha256:") {
		return nil, errors.New("die Prüfsumme des heruntergeladenen Charts stimmt nicht")
	}
	return body, nil
}

func (client *UpstreamClient) get(ctx context.Context, target, accept string, limit int64, scope string) ([]byte, error) {
	res, err := client.do(ctx, http.MethodGet, target, accept, scope)
	if err != nil {
		return nil, err
	}
	return readLimited(res, limit)
}

// do sends a request and handles the registry auth challenge: a Bearer
// challenge is answered with a token from the realm (anonymous, or with the
// configured credentials), a Basic challenge with the credentials.
func (client *UpstreamClient) do(ctx context.Context, method, target, accept, scope string) (*http.Response, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	tokenKey := parsed.Host + "|" + scope

	send := func(authorization string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, target, nil)
		if err != nil {
			return nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		req.Header.Set("User-Agent", "JustApps-Helm/1.0")
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		return client.http.Do(req)
	}

	authorization := ""
	if token, ok := client.tokens[tokenKey]; ok {
		authorization = "Bearer " + token
	} else if scope == "" && client.username != "" {
		authorization = basicAuthorization(client.username, client.password)
	}

	res, err := send(authorization)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized {
		challenge := res.Header.Get("WWW-Authenticate")
		drain(res)
		scheme, params := parseChallenge(challenge)
		switch scheme {
		case "bearer":
			token, err := client.fetchToken(ctx, params, scope)
			if err != nil {
				return nil, err
			}
			client.tokens[tokenKey] = token
			res, err = send("Bearer " + token)
			if err != nil {
				return nil, err
			}
		case "basic":
			if client.username == "" {
				return nil, errors.New("das Upstream-Repository verlangt eine Anmeldung")
			}
			res, err = send(basicAuthorization(client.username, client.password))
			if err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("das Upstream-Repository verlangt eine Anmeldung")
		}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		message := res.Status
		if snippet, _ := io.ReadAll(io.LimitReader(res.Body, 300)); len(bytes.TrimSpace(snippet)) > 0 && res.StatusCode != http.StatusUnauthorized {
			message += ": " + strings.TrimSpace(string(snippet))
		}
		drain(res)
		return nil, fmt.Errorf("Upstream antwortete mit %s", message)
	}
	return res, nil
}

func (client *UpstreamClient) fetchToken(ctx context.Context, params map[string]string, scope string) (string, error) {
	realm := params["realm"]
	if realm == "" {
		return "", errors.New("die Registry nennt keinen Token-Endpunkt")
	}
	tokenURL, err := url.Parse(realm)
	if err != nil || (tokenURL.Scheme != "https" && tokenURL.Scheme != "http") {
		return "", errors.New("ungültiger Token-Endpunkt der Registry")
	}
	query := tokenURL.Query()
	if service := params["service"]; service != "" {
		query.Set("service", service)
	}
	if challengeScope := params["scope"]; challengeScope != "" {
		query.Set("scope", challengeScope)
	} else if scope != "" {
		query.Set("scope", scope)
	}
	tokenURL.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "JustApps-Helm/1.0")
	if client.username != "" {
		req.SetBasicAuth(client.username, client.password)
	}
	res, err := client.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("Registry-Token konnte nicht geholt werden: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		drain(res)
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			return "", errors.New("die Registry hat die Anmeldung abgelehnt")
		}
		return "", fmt.Errorf("Token-Endpunkt antwortete mit %s", res.Status)
	}
	body, err := readLimited(res, maxUpstreamMetaBytes)
	if err != nil {
		return "", err
	}
	var response struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return "", fmt.Errorf("Token-Antwort ist ungültig: %w", err)
	}
	if response.Token != "" {
		return response.Token, nil
	}
	if response.AccessToken != "" {
		return response.AccessToken, nil
	}
	return "", errors.New("die Registry hat kein Token geliefert")
}

var challengeParamPattern = regexp.MustCompile(`([a-zA-Z_]+)="([^"]*)"`)

func parseChallenge(header string) (string, map[string]string) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", nil
	}
	parts := strings.SplitN(header, " ", 2)
	params := map[string]string{}
	if len(parts) == 2 {
		for _, match := range challengeParamPattern.FindAllStringSubmatch(parts[1], -1) {
			params[strings.ToLower(match[1])] = match[2]
		}
	}
	return strings.ToLower(parts[0]), params
}

func basicAuthorization(username, password string) string {
	req, _ := http.NewRequest(http.MethodGet, "http://localhost", nil)
	req.SetBasicAuth(username, password)
	return req.Header.Get("Authorization")
}

func readLimited(res *http.Response, limit int64) ([]byte, error) {
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("Antwort konnte nicht gelesen werden: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("Antwort ist größer als %d MB", limit/1024/1024)
	}
	return body, nil
}

func drain(res *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64*1024))
	_ = res.Body.Close()
}

func sortVersionsDesc(versions []UpstreamVersion) {
	sort.SliceStable(versions, func(i, j int) bool {
		left, leftErr := semver.NewVersion(versions[i].Version)
		right, rightErr := semver.NewVersion(versions[j].Version)
		if leftErr != nil || rightErr != nil {
			return versions[i].Version > versions[j].Version
		}
		return left.GreaterThan(right)
	})
}
