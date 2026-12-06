package helmcharts

import (
	"net/url"
	"sort"
	"time"

	"justapps-backend/pkg/models"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v4"
)

// ChartWithVersions is a chart and its versions, as the index needs them.
type ChartWithVersions struct {
	Chart    models.HelmChart
	Versions []models.HelmChartVersion
}

// PackageURL is the download URL of a version below the repository base URL.
// The file name matches what `helm package` would produce, so `helm pull`
// saves "<name>-<version>.tgz".
func PackageURL(repoBaseURL, chartName, version string) string {
	return repoBaseURL + "/charts/" + url.PathEscape(chartName) + "/" + url.PathEscape(chartName+"-"+version+".tgz")
}

// BuildIndex renders a classic Helm repository index.yaml. repoBaseURL is the
// absolute URL of the repository (without trailing slash).
func BuildIndex(charts []ChartWithVersions, repoBaseURL string, generated time.Time) ([]byte, error) {
	entries := map[string][]map[string]any{}
	for _, item := range charts {
		versions := append([]models.HelmChartVersion(nil), item.Versions...)
		sortChartVersionsDesc(versions)
		list := make([]map[string]any, 0, len(versions))
		for _, version := range versions {
			entry := map[string]any{}
			for key, value := range version.Metadata {
				entry[key] = value
			}
			if _, ok := entry["apiVersion"]; !ok {
				entry["apiVersion"] = "v2"
			}
			// The index name is the JustApps name, which may be an alias.
			entry["name"] = item.Chart.Name
			entry["version"] = version.Version
			if version.AppVersion != "" {
				entry["appVersion"] = version.AppVersion
			}
			if version.Description != "" {
				entry["description"] = version.Description
			}
			entry["created"] = version.CreatedAt.UTC().Format(time.RFC3339Nano)
			if version.Digest != "" {
				entry["digest"] = version.Digest
			}
			entry["urls"] = []string{PackageURL(repoBaseURL, item.Chart.Name, version.Version)}
			list = append(list, entry)
		}
		if len(list) > 0 {
			entries[item.Chart.Name] = list
		}
	}

	index := map[string]any{
		"apiVersion": "v1",
		"entries":    entries,
		"generated":  generated.UTC().Format(time.RFC3339Nano),
	}
	return yaml.Marshal(index)
}

func sortChartVersionsDesc(versions []models.HelmChartVersion) {
	sort.SliceStable(versions, func(i, j int) bool {
		left, leftErr := semver.NewVersion(versions[i].Version)
		right, rightErr := semver.NewVersion(versions[j].Version)
		if leftErr != nil || rightErr != nil {
			return versions[i].Version > versions[j].Version
		}
		return left.GreaterThan(right)
	})
}

// SortVersionsDesc sorts versions newest first by SemVer.
func SortVersionsDesc(versions []models.HelmChartVersion) {
	sortChartVersionsDesc(versions)
}
