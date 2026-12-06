// Package helmcharts hosts Helm charts for JustApps apps: it validates and
// packages charts, stores them, mirrors upstream charts and renders the
// classic Helm repository index.
package helmcharts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v4"
)

const (
	// maxChartUnpackedBytes bounds what one chart may expand to, so a small
	// gzip bomb cannot exhaust memory.
	maxChartUnpackedBytes = 50 * 1024 * 1024
	maxChartFiles         = 2000
)

var chartNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9_.]*[a-z0-9])?$`)

// packageModTime is the fixed timestamp written into packages JustApps builds,
// so packaging the same files twice gives the same digest.
var packageModTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// ChartDependency is one entry of Chart.yaml dependencies (or requirements.yaml).
type ChartDependency struct {
	Name       string `yaml:"name" json:"name"`
	Version    string `yaml:"version" json:"version"`
	Repository string `yaml:"repository" json:"repository"`
	Alias      string `yaml:"alias,omitempty" json:"alias,omitempty"`
	Condition  string `yaml:"condition,omitempty" json:"condition,omitempty"`
}

// ChartInfo is what JustApps needs to know about a chart package.
type ChartInfo struct {
	Name         string
	Version      string
	AppVersion   string
	Description  string
	APIVersion   string
	Metadata     map[string]any
	Dependencies []ChartDependency
	// Vendored lists the subcharts present under charts/ (directory names and
	// .tgz file names without extension).
	Vendored []string
}

// ValidateChartName reports whether name is a usable Helm chart name.
func ValidateChartName(name string) error {
	if len(name) == 0 || len(name) > 100 || !chartNamePattern.MatchString(name) {
		return fmt.Errorf("ungültiger Chart-Name %q: erlaubt sind Kleinbuchstaben, Ziffern, '-', '_' und '.'", name)
	}
	return nil
}

// ParseChartYAML reads Chart.yaml content and checks the required fields.
func ParseChartYAML(content []byte) (ChartInfo, error) {
	metadata := map[string]any{}
	if err := yaml.Unmarshal(content, &metadata); err != nil {
		return ChartInfo{}, fmt.Errorf("Chart.yaml ist kein gültiges YAML: %w", err)
	}
	metadata = normalizeYAMLMap(metadata).(map[string]any)

	info := ChartInfo{Metadata: metadata}
	info.Name = stringField(metadata, "name")
	info.Version = stringField(metadata, "version")
	info.AppVersion = stringField(metadata, "appVersion")
	info.Description = stringField(metadata, "description")
	info.APIVersion = stringField(metadata, "apiVersion")
	if info.APIVersion == "" {
		info.APIVersion = "v1"
		metadata["apiVersion"] = "v1"
	}
	if info.APIVersion != "v1" && info.APIVersion != "v2" {
		return ChartInfo{}, fmt.Errorf("Chart.yaml: apiVersion %q wird nicht unterstützt", info.APIVersion)
	}
	if err := ValidateChartName(info.Name); err != nil {
		return ChartInfo{}, fmt.Errorf("Chart.yaml: %w", err)
	}
	if info.Version == "" {
		return ChartInfo{}, errors.New("Chart.yaml: version fehlt")
	}
	if _, err := semver.StrictNewVersion(strings.TrimPrefix(info.Version, "v")); err != nil {
		if _, looseErr := semver.NewVersion(info.Version); looseErr != nil {
			return ChartInfo{}, fmt.Errorf("Chart.yaml: version %q ist keine SemVer-Version", info.Version)
		}
	}

	var deps struct {
		Dependencies []ChartDependency `yaml:"dependencies"`
	}
	if err := yaml.Unmarshal(content, &deps); err == nil {
		info.Dependencies = deps.Dependencies
	}
	return info, nil
}

// InspectPackage validates a packaged chart (.tgz) and returns its metadata.
// It rejects archives with unsafe paths, more than one top-level directory or
// without a Chart.yaml.
func InspectPackage(data []byte) (ChartInfo, error) {
	files, err := readArchive(data)
	if err != nil {
		return ChartInfo{}, err
	}

	topLevel := ""
	for name := range files {
		root := strings.SplitN(name, "/", 2)[0]
		if topLevel == "" {
			topLevel = root
		} else if root != topLevel {
			return ChartInfo{}, errors.New("das Archiv muss genau ein Chart-Verzeichnis enthalten")
		}
	}
	if topLevel == "" {
		return ChartInfo{}, errors.New("das Archiv ist leer")
	}

	chartYAML, ok := files[topLevel+"/Chart.yaml"]
	if !ok {
		return ChartInfo{}, errors.New("Chart.yaml fehlt im Chart-Verzeichnis")
	}
	info, err := ParseChartYAML(chartYAML)
	if err != nil {
		return ChartInfo{}, err
	}
	if info.APIVersion == "v1" && len(info.Dependencies) == 0 {
		if requirements, ok := files[topLevel+"/requirements.yaml"]; ok {
			var deps struct {
				Dependencies []ChartDependency `yaml:"dependencies"`
			}
			if err := yaml.Unmarshal(requirements, &deps); err == nil {
				info.Dependencies = deps.Dependencies
			}
		}
	}
	info.Vendored = vendoredSubcharts(files, topLevel+"/")
	return info, nil
}

// readArchive unpacks a gzip tar into memory, keyed by cleaned path.
func readArchive(data []byte) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("die Datei ist kein gzip-Archiv (.tgz)")
	}
	defer gz.Close()

	reader := tar.NewReader(io.LimitReader(gz, maxChartUnpackedBytes+1))
	files := map[string][]byte{}
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("das tar-Archiv ist beschädigt: %w", err)
		}
		switch header.Typeflag {
		case tar.TypeDir, tar.TypeXGlobalHeader, tar.TypeXHeader:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("nicht unterstützter Eintrag im Archiv: %s", header.Name)
		}
		name, err := safeArchivePath(header.Name)
		if err != nil {
			return nil, err
		}
		if len(files) >= maxChartFiles {
			return nil, fmt.Errorf("das Chart enthält mehr als %d Dateien", maxChartFiles)
		}
		total += header.Size
		if total > maxChartUnpackedBytes {
			return nil, errors.New("das Chart ist entpackt größer als 50 MB")
		}
		content, err := io.ReadAll(io.LimitReader(reader, header.Size))
		if err != nil {
			return nil, fmt.Errorf("Archiv-Eintrag %s konnte nicht gelesen werden: %w", name, err)
		}
		files[name] = content
	}
	return files, nil
}

func safeArchivePath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("absoluter Pfad im Archiv: %s", name)
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("unzulässiger Pfad im Archiv: %s", name)
	}
	return cleaned, nil
}

func vendoredSubcharts(files map[string][]byte, chartRoot string) []string {
	seen := map[string]struct{}{}
	prefix := chartRoot + "charts/"
	for name := range files {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(name, prefix)
		first := strings.SplitN(rest, "/", 2)
		if len(first) == 2 {
			seen[first[0]] = struct{}{}
		} else if strings.HasSuffix(first[0], ".tgz") {
			seen[strings.TrimSuffix(first[0], ".tgz")] = struct{}{}
		}
	}
	result := make([]string, 0, len(seen))
	for name := range seen {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

// IsDependencyVendored reports whether a dependency is present under charts/,
// either as an unpacked directory or as a <name>-<version>.tgz.
func IsDependencyVendored(dep ChartDependency, vendored []string) bool {
	for _, entry := range vendored {
		if entry == dep.Name || strings.HasPrefix(entry, dep.Name+"-") {
			return true
		}
	}
	return false
}

// PackageFiles builds a deterministic .tgz from chart files given relative to
// the chart root. All entries are placed under "<chartName>/".
func PackageFiles(chartName string, files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	gz.ModTime = packageModTime
	tw := tar.NewWriter(gz)
	for _, name := range names {
		content := files[name]
		header := &tar.Header{
			Name:     chartName + "/" + name,
			Mode:     0o644,
			Size:     int64(len(content)),
			ModTime:  packageModTime,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := tw.Write(content); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// Digest returns the hex sha256 of data, the format index.yaml uses.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HelmIgnore is a minimal .helmignore matcher: glob patterns per line,
// "#" comments, trailing "/" for directories and "!" negation.
type HelmIgnore struct {
	rules []ignoreRule
}

type ignoreRule struct {
	pattern string
	negate  bool
	dirOnly bool
}

func ParseHelmIgnore(content string) HelmIgnore {
	var ignore HelmIgnore
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rule := ignoreRule{}
		if strings.HasPrefix(line, "!") {
			rule.negate = true
			line = strings.TrimPrefix(line, "!")
		}
		if strings.HasSuffix(line, "/") {
			rule.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		rule.pattern = strings.TrimPrefix(line, "/")
		if rule.pattern != "" {
			ignore.rules = append(ignore.rules, rule)
		}
	}
	return ignore
}

// Ignored reports whether a file path relative to the chart root is excluded.
// A file is excluded when it or any parent directory matches.
func (ignore HelmIgnore) Ignored(filePath string) bool {
	parts := strings.Split(filePath, "/")
	ignored := false
	for _, rule := range ignore.rules {
		for index := range parts {
			isDir := index < len(parts)-1
			if rule.dirOnly && !isDir {
				continue
			}
			candidate := strings.Join(parts[:index+1], "/")
			matched := matchGlob(rule.pattern, candidate)
			if !matched && !strings.Contains(rule.pattern, "/") {
				matched = matchGlob(rule.pattern, parts[index])
			}
			if matched {
				ignored = !rule.negate
				break
			}
		}
	}
	return ignored
}

func matchGlob(pattern, name string) bool {
	matched, err := path.Match(pattern, name)
	return err == nil && matched
}

func stringField(values map[string]any, key string) string {
	value, ok := values[key]
	if !ok || value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

// normalizeYAMLMap turns map[any]any (possible in nested YAML) into
// map[string]any so the metadata can be stored as JSON.
func normalizeYAMLMap(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			typed[key] = normalizeYAMLMap(nested)
		}
		return typed
	case map[any]any:
		converted := make(map[string]any, len(typed))
		for key, nested := range typed {
			converted[fmt.Sprint(key)] = normalizeYAMLMap(nested)
		}
		return converted
	case []any:
		for index, nested := range typed {
			typed[index] = normalizeYAMLMap(nested)
		}
		return typed
	default:
		return value
	}
}
