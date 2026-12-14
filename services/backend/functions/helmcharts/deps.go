package helmcharts

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v4"
)

// LocalChartLoader returns the files of a chart directory relative to the
// directory, for file:// dependencies. dir is relative to the repository root.
type LocalChartLoader func(ctx context.Context, dir string) (map[string][]byte, error)

// DependencyResolver vendors missing chart dependencies into charts/.
type DependencyResolver struct {
	Client *UpstreamClient
	// LoadLocal loads file:// dependencies; nil when the chart has no
	// repository around it (an upload).
	LoadLocal LocalChartLoader
	// ChartDir is the chart's directory in the repository, used to resolve
	// relative file:// paths.
	ChartDir string
}

// Resolve adds every dependency that is not yet under charts/ to files and
// returns a warning for each one it could not resolve. files are relative to
// the chart root and are changed in place.
func (resolver DependencyResolver) Resolve(ctx context.Context, files map[string][]byte, info ChartInfo) []string {
	if len(info.Dependencies) == 0 {
		return nil
	}
	vendored := vendoredSubcharts(prefixFiles(files, "chart/"), "chart/")
	locked := lockedVersions(files)

	var warnings []string
	for _, dep := range info.Dependencies {
		if dep.Name == "" || IsDependencyVendored(dep, vendored) {
			continue
		}
		version := dep.Version
		if lockedVersion, ok := locked[dep.Name]; ok {
			version = lockedVersion
		}
		if err := resolver.resolveOne(ctx, files, dep, version); err != nil {
			warnings = append(warnings, fmt.Sprintf("Abhängigkeit %s (%s) konnte nicht aufgelöst werden: %v", dep.Name, displayRepository(dep.Repository), err))
		}
	}
	return warnings
}

func (resolver DependencyResolver) resolveOne(ctx context.Context, files map[string][]byte, dep ChartDependency, version string) error {
	repository := strings.TrimSpace(dep.Repository)
	switch {
	case repository == "":
		return fmt.Errorf("kein Repository angegeben und nicht unter charts/ enthalten")
	case strings.HasPrefix(repository, "@"), strings.HasPrefix(repository, "alias:"):
		return fmt.Errorf("Repository-Aliase aus einer lokalen Helm-Konfiguration können nicht aufgelöst werden; tragen Sie die URL ein")
	case strings.HasPrefix(repository, "file://"):
		return resolver.resolveLocal(ctx, files, dep, strings.TrimPrefix(repository, "file://"))
	case strings.HasPrefix(repository, "oci://"), strings.HasPrefix(repository, "https://"), strings.HasPrefix(repository, "http://"):
		if resolver.Client == nil {
			return fmt.Errorf("kein Upstream-Zugriff verfügbar")
		}
		ref, err := ParseUpstreamRef(repository, dep.Name)
		if err != nil {
			return err
		}
		upstream, err := resolver.resolveRemoteVersion(ctx, ref, version)
		if err != nil {
			return err
		}
		data, err := resolver.Client.Download(ctx, upstream.URL, upstream.Digest)
		if err != nil {
			return err
		}
		subchart, err := InspectPackage(data)
		if err != nil {
			return fmt.Errorf("heruntergeladenes Chart ist ungültig: %w", err)
		}
		files["charts/"+subchart.Name+"-"+subchart.Version+".tgz"] = data
		return nil
	default:
		return fmt.Errorf("nicht unterstütztes Repository-Schema")
	}
}

func (resolver DependencyResolver) resolveRemoteVersion(ctx context.Context, ref UpstreamRef, version string) (UpstreamVersion, error) {
	filter := VersionFilter{Constraint: version}
	constraint, err := filter.compile()
	if err != nil {
		return UpstreamVersion{}, err
	}
	if ref.Kind == "http" {
		versions, _, err := resolver.Client.listHTTPVersions(ctx, ref, filter, constraint)
		if err != nil {
			return UpstreamVersion{}, err
		}
		if len(versions) == 0 {
			filter.IncludePrerelease = true
			versions, _, err = resolver.Client.listHTTPVersions(ctx, ref, filter, constraint)
			if err != nil {
				return UpstreamVersion{}, err
			}
		}
		if len(versions) == 0 {
			return UpstreamVersion{}, fmt.Errorf("keine Version passt zu %q", version)
		}
		return versions[0], nil
	}

	tags, err := resolver.Client.listOCITags(ctx, ref)
	if err != nil {
		return UpstreamVersion{}, err
	}
	var best *semver.Version
	for _, includePrerelease := range []bool{false, true} {
		filter.IncludePrerelease = includePrerelease
		for _, tag := range tags {
			parsed, err := semver.NewVersion(strings.ReplaceAll(tag, "_", "+"))
			if err != nil || !filter.accepts(constraint, parsed) {
				continue
			}
			if best == nil || parsed.GreaterThan(best) {
				best = parsed
			}
		}
		if best != nil {
			break
		}
	}
	if best == nil {
		return UpstreamVersion{}, fmt.Errorf("keine Version passt zu %q", version)
	}
	return resolver.Client.inspectOCIVersion(ctx, ref, best.Original())
}

func (resolver DependencyResolver) resolveLocal(ctx context.Context, files map[string][]byte, dep ChartDependency, relative string) error {
	if resolver.LoadLocal == nil {
		return fmt.Errorf("lokale Abhängigkeiten müssen bei hochgeladenen Charts unter charts/ enthalten sein")
	}
	dir := path.Clean(path.Join(resolver.ChartDir, relative))
	if dir == "." || strings.HasPrefix(dir, "../") || dir == ".." {
		return fmt.Errorf("Pfad %q liegt außerhalb des Repositorys", relative)
	}
	subFiles, err := resolver.LoadLocal(ctx, dir)
	if err != nil {
		return err
	}
	if _, ok := subFiles["Chart.yaml"]; !ok {
		return fmt.Errorf("unter %s liegt kein Chart.yaml", dir)
	}
	for name, content := range subFiles {
		files["charts/"+dep.Name+"/"+name] = content
	}
	return nil
}

func lockedVersions(files map[string][]byte) map[string]string {
	result := map[string]string{}
	for _, lockFile := range []string{"Chart.lock", "requirements.lock"} {
		content, ok := files[lockFile]
		if !ok {
			continue
		}
		var lock struct {
			Dependencies []ChartDependency `yaml:"dependencies"`
		}
		if err := yaml.Unmarshal(content, &lock); err != nil {
			continue
		}
		for _, dep := range lock.Dependencies {
			if dep.Name != "" && dep.Version != "" {
				result[dep.Name] = dep.Version
			}
		}
	}
	return result
}

func prefixFiles(files map[string][]byte, prefix string) map[string][]byte {
	result := make(map[string][]byte, len(files))
	for name, content := range files {
		result[prefix+name] = content
	}
	return result
}

func displayRepository(repository string) string {
	if strings.TrimSpace(repository) == "" {
		return "ohne Repository"
	}
	return repository
}
