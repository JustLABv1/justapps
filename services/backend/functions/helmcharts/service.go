package helmcharts

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"justapps-backend/config"
	aifunc "justapps-backend/functions/ai"
	gitlabsync "justapps-backend/functions/integrations/gitlab"
	"justapps-backend/pkg/models"

	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
	"go.yaml.in/yaml/v4"
)

const (
	maxGitChartBytes = 20 * 1024 * 1024
	maxGitChartFiles = 1000

	StatusRefreshing = "refreshing"
	StatusNever      = "never"
	StatusSuccess    = "success"
	StatusWarning    = "warning"
	StatusError      = "error"
)

var (
	ErrVersionExists = errors.New("diese Chart-Version existiert bereits; löschen Sie sie zuerst, um sie neu hochzuladen")
	ErrNameTaken     = errors.New("der Chart-Name ist in JustApps bereits vergeben; wählen Sie einen anderen Namen (Alias)")
	ErrNotCached     = errors.New("das Chart-Paket ist nicht verfügbar")
)

// dataPath returns the backend data directory.
func dataPath() string {
	if config.Config == nil {
		return ""
	}
	return config.Config.DataPath
}

// LoadAppCharts returns an app's charts with their versions.
func LoadAppCharts(ctx context.Context, db bun.IDB, appIDs ...string) ([]ChartWithVersions, error) {
	if len(appIDs) == 0 {
		return nil, nil
	}
	var charts []models.HelmChart
	if err := db.NewSelect().Model(&charts).Where("app_id IN (?)", bun.In(appIDs)).OrderExpr("lower(name) ASC").Scan(ctx); err != nil {
		return nil, err
	}
	return attachVersions(ctx, db, charts)
}

// LoadAllCharts returns every chart with its versions.
func LoadAllCharts(ctx context.Context, db bun.IDB) ([]ChartWithVersions, error) {
	var charts []models.HelmChart
	if err := db.NewSelect().Model(&charts).OrderExpr("lower(name) ASC").Scan(ctx); err != nil {
		return nil, err
	}
	return attachVersions(ctx, db, charts)
}

func attachVersions(ctx context.Context, db bun.IDB, charts []models.HelmChart) ([]ChartWithVersions, error) {
	result := make([]ChartWithVersions, len(charts))
	if len(charts) == 0 {
		return result, nil
	}
	ids := make([]uuid.UUID, len(charts))
	byID := make(map[uuid.UUID]int, len(charts))
	for index, chart := range charts {
		if chart.LastRefreshStatus == StatusRefreshing && !ChartRefreshRunning(chart) {
			chart.LastRefreshStatus = StatusError
			chart.LastRefreshError = "Der Chart-Abgleich wurde unterbrochen oder hat sein Zeitlimit überschritten. Bitte erneut starten."
		}
		ids[index] = chart.ID
		byID[chart.ID] = index
		result[index] = ChartWithVersions{Chart: chart, Versions: []models.HelmChartVersion{}}
	}
	var versions []models.HelmChartVersion
	if err := db.NewSelect().Model(&versions).Where("chart_id IN (?)", bun.In(ids)).Scan(ctx); err != nil {
		return nil, err
	}
	for _, version := range versions {
		index := byID[version.ChartID]
		result[index].Versions = append(result[index].Versions, version)
	}
	for index := range result {
		sortChartVersionsDesc(result[index].Versions)
	}
	return result, nil
}

// FindChartByName looks a chart up by its (case-insensitive) index name.
func FindChartByName(ctx context.Context, db bun.IDB, name string) (models.HelmChart, error) {
	var chart models.HelmChart
	err := db.NewSelect().Model(&chart).Where("lower(name) = lower(?)", name).Scan(ctx)
	return chart, err
}

// NameTaken reports whether another chart already uses the index name.
func NameTaken(ctx context.Context, db bun.IDB, name string, exceptID uuid.UUID) (bool, error) {
	query := db.NewSelect().Model((*models.HelmChart)(nil)).Where("lower(name) = lower(?)", name)
	if exceptID != uuid.Nil {
		query = query.Where("id <> ?", exceptID)
	}
	return query.Exists(ctx)
}

// publishPackage stores a package as a version of the chart. With
// replaceChanged an existing version whose content differs is replaced
// (git charts that were changed without a version bump); otherwise an
// existing version is an error.
func publishPackage(ctx context.Context, db bun.IDB, chart models.HelmChart, data []byte, info ChartInfo, warnings []string, replaceChanged bool) (models.HelmChartVersion, bool, error) {
	digest := Digest(data)
	now := time.Now().UTC()

	var existing models.HelmChartVersion
	err := db.NewSelect().Model(&existing).Where("chart_id = ? AND version = ?", chart.ID, info.Version).Scan(ctx)
	switch {
	case err == nil:
		if existing.Digest == digest && existing.StoragePath != "" {
			if !equalStrings(existing.Warnings, warnings) {
				existing.Warnings = nonNil(warnings)
				existing.UpdatedAt = now
				_, _ = db.NewUpdate().Model(&existing).Column("warnings", "updated_at").WherePK().Exec(ctx)
			}
			return existing, false, nil
		}
		if !replaceChanged {
			return models.HelmChartVersion{}, false, ErrVersionExists
		}
		relative, err := storePackage(dataPath(), chart.ID, info.Version, data)
		if err != nil {
			return models.HelmChartVersion{}, false, err
		}
		existing.Digest = digest
		existing.SizeBytes = int64(len(data))
		existing.StoragePath = relative
		existing.AppVersion = info.AppVersion
		existing.Description = info.Description
		existing.Metadata = info.Metadata
		existing.Warnings = append(nonNil(warnings), "Der Inhalt wurde ohne neue Versionsnummer geändert; Clients mit zwischengespeicherter Version sehen die Änderung eventuell nicht.")
		existing.CreatedAt = now
		existing.UpdatedAt = now
		_, err = db.NewUpdate().Model(&existing).
			Column("digest", "size_bytes", "storage_path", "app_version", "description", "metadata", "warnings", "created_at", "updated_at").
			WherePK().Exec(ctx)
		return existing, true, err
	case !errors.Is(err, sql.ErrNoRows):
		return models.HelmChartVersion{}, false, err
	}

	relative, err := storePackage(dataPath(), chart.ID, info.Version, data)
	if err != nil {
		return models.HelmChartVersion{}, false, err
	}
	version := models.HelmChartVersion{
		ID:          uuid.New(),
		ChartID:     chart.ID,
		Version:     info.Version,
		AppVersion:  info.AppVersion,
		Description: info.Description,
		Digest:      digest,
		SizeBytes:   int64(len(data)),
		StoragePath: relative,
		Metadata:    info.Metadata,
		Warnings:    nonNil(warnings),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if _, err := db.NewInsert().Model(&version).Exec(ctx); err != nil {
		removePackage(dataPath(), relative)
		return models.HelmChartVersion{}, false, err
	}
	return version, true, nil
}

// UploadResult describes what an upload did.
type UploadResult struct {
	Chart   models.HelmChart
	Version models.HelmChartVersion
}

// UploadPackage validates an uploaded .tgz and publishes it. The package goes
// to the app's upload chart with the same Chart.yaml name; when there is none
// a new chart is created, named alias or the Chart.yaml name.
func UploadPackage(ctx context.Context, db *bun.DB, appID string, data []byte, alias string) (UploadResult, error) {
	return uploadPackage(ctx, db, appID, data, alias, nil, nil, nil, uuid.Nil, uuid.Nil, "")
}

// UploadOCIPackage atomically publishes a chart and its original OCI manifest.
func UploadOCIPackage(ctx context.Context, db *bun.DB, appID string, data, manifest, config, provenance []byte) (UploadResult, error) {
	return uploadPackage(ctx, db, appID, data, "", manifest, config, provenance, uuid.Nil, uuid.Nil, "")
}

// UploadRegistryPackage publishes to a stable, user-owned registry repository.
// expectedAppID prevents publishing under stale permissions while linking races.
func UploadRegistryPackage(ctx context.Context, db *bun.DB, expectedAppID string, ownerID, spaceID uuid.UUID, repository string, data, manifest, config, provenance []byte) (UploadResult, error) {
	return uploadPackage(ctx, db, expectedAppID, data, "", manifest, config, provenance, ownerID, spaceID, repository)
}

func uploadPackage(ctx context.Context, db *bun.DB, appID string, data []byte, alias string, manifest, config, provenance []byte, registryOwner, registrySpace uuid.UUID, repository string) (UploadResult, error) {
	info, err := InspectPackage(data)
	if err != nil {
		return UploadResult{}, err
	}

	var warnings []string
	for _, dep := range info.Dependencies {
		if dep.Name != "" && !IsDependencyVendored(dep, info.Vendored) {
			warnings = append(warnings, fmt.Sprintf("Abhängigkeit %s ist nicht im Paket enthalten. Führen Sie vor dem Packen `helm dependency build` aus, sonst schlägt die Installation fehl.", dep.Name))
		}
	}

	var result UploadResult
	err = db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// Serialize uploads for a source name across backend instances. This
		// protects immutable versions, package paths and global alias allocation.
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "helm-upload:"+info.Name); err != nil {
			return err
		}
		var chart models.HelmChart
		query := tx.NewSelect().Model(&chart)
		if repository != "" {
			query = query.Where("oci_repository = ?", repository)
		} else {
			query = query.Where("app_id = ? AND source = ? AND source_name = ?", appID, models.HelmSourceUpload, info.Name)
		}
		err := query.Limit(1).Scan(ctx)
		if err == nil && repository != "" && (chart.AppID != appID || (chart.RegistryOwnerID != registryOwner || chart.RegistrySpaceID != registrySpace)) {
			return ErrNameTaken
		}
		if err == nil && repository == "" && chart.OCIRepository != "" {
			return ErrNameTaken
		}
		if errors.Is(err, sql.ErrNoRows) {
			name := strings.TrimSpace(alias)
			if name == "" {
				name = info.Name
			}
			if err := ValidateChartName(name); err != nil {
				return err
			}
			taken, err := NameTaken(ctx, tx, name, uuid.Nil)
			if err != nil {
				return err
			}
			if taken && manifest != nil {
				// The classic index has a global namespace; OCI is app-scoped.
				// Keep the original name in source_name and allocate an alias.
				if repository != "" {
					scope := registryOwner
					if registrySpace != uuid.Nil {
						scope = registrySpace
					}
					prefix := info.Name
					if len(prefix) > 90 {
						prefix = prefix[:90]
					}
					name = prefix + "-" + scope.String()[:8]
				} else {
					name = appID + "-" + info.Name
				}
				if err := ValidateChartName(name); err != nil {
					return err
				}
				taken, err = NameTaken(ctx, tx, name, uuid.Nil)
				if err != nil {
					return err
				}
			}
			if taken {
				return ErrNameTaken
			}
			now := time.Now().UTC()
			chart = models.HelmChart{
				ID:                  uuid.New(),
				RegistryOwnerID:     registryOwner,
				RegistrySpaceID:     registrySpace,
				OCIRepository:       repository,
				AppID:               appID,
				Name:                name,
				SourceName:          info.Name,
				Source:              models.HelmSourceUpload,
				UseProxy:            true,
				LastRefreshStatus:   StatusSuccess,
				LastRefreshWarnings: []string{},
				LastRefreshedAt:     now,
				CreatedAt:           now,
				UpdatedAt:           now,
			}
			if _, err := tx.NewInsert().Model(&chart).Exec(ctx); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}

		version, _, err := publishPackage(ctx, tx, chart, data, info, warnings, false)
		if err != nil {
			return err
		}
		if manifest != nil {
			if len(version.OCIManifest) > 0 && !bytes.Equal(version.OCIManifest, manifest) {
				return ErrVersionExists
			}
			version.OCIManifest, version.OCIConfig, version.OCIProvenance = manifest, config, provenance
			if _, err := tx.NewUpdate().Model(&version).Column("oci_manifest", "oci_config", "oci_provenance").WherePK().Exec(ctx); err != nil {
				return err
			}
		}
		chart.LastRefreshedAt = time.Now().UTC()
		chart.LastRefreshStatus = statusFor(warnings, nil)
		chart.LastRefreshError = ""
		chart.LastRefreshWarnings = nonNil(warnings)
		chart.UpdatedAt = chart.LastRefreshedAt
		if _, err := tx.NewUpdate().Model(&chart).
			Column("last_refreshed_at", "last_refresh_status", "last_refresh_error", "last_refresh_warnings", "updated_at").
			WherePK().Exec(ctx); err != nil {
			return err
		}
		result = UploadResult{Chart: chart, Version: version}
		return nil
	})
	return result, err
}

const chartRefreshTimeout = 5 * time.Minute

// ChartRefreshRunning includes a short grace period for persisting the result.
func ChartRefreshRunning(chart models.HelmChart) bool {
	return chart.LastRefreshStatus == StatusRefreshing && time.Since(chart.UpdatedAt) < chartRefreshTimeout+10*time.Second
}

// StartChartRefresh records the pending work before returning to the client.
// A database lease prevents duplicate refreshes across backend instances and
// expires if the process exits before saving its result.
func StartChartRefresh(ctx context.Context, db *bun.DB, chart models.HelmChart) error {
	if chart.Source == models.HelmSourceUpload {
		return nil
	}
	now := time.Now().UTC()
	result, err := db.NewUpdate().Model((*models.HelmChart)(nil)).
		Set("last_refresh_status = ?", StatusRefreshing).
		Set("last_refresh_error = ?", "").
		Set("updated_at = ?", now).
		Where("id = ?", chart.ID).
		Where("last_refresh_status <> ? OR updated_at < ?", StatusRefreshing, now.Add(-chartRefreshTimeout-10*time.Second)).Exec(ctx)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	go func() {
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chartRefreshTimeout)
		defer cancel()
		if err := RefreshChart(refreshCtx, db, chart); err != nil {
			log.WithError(err).WithField("chart", chart.Name).Warn("Helm: background chart refresh failed")
		}
	}()
	return nil
}

// RefreshChart re-reads a chart from its source: the upstream version list,
// or a fresh package from the linked repository. Uploads have nothing to
// refresh.
func RefreshChart(ctx context.Context, db *bun.DB, chart models.HelmChart) error {
	switch chart.Source {
	case models.HelmSourceUpstream:
		return RefreshUpstream(ctx, db, chart)
	case models.HelmSourceGit:
		var link models.GitLabAppLink
		if err := db.NewSelect().Model(&link).Where("app_id = ?", chart.AppID).Scan(ctx); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				err = errors.New("für die App ist kein Repository verknüpft")
			}
			saveStatus(ctx, db, &chart, nil, err)
			return err
		}
		provider, found, err := gitlabsync.ResolveProvider(ctx, db, config.Config, link.ProviderKey)
		if err == nil && (!found || !provider.Enabled) {
			err = errors.New("der Repository-Provider der App ist nicht verfügbar")
		}
		if err != nil {
			saveStatus(ctx, db, &chart, nil, err)
			return err
		}
		return syncGitChart(ctx, db, provider, link, chart)
	default:
		return nil
	}
}

// SyncGitCharts packages every git chart of the synced app. It is registered
// as a repository post-sync hook.
func SyncGitCharts(ctx context.Context, db *bun.DB, provider gitlabsync.ProviderRuntime, link models.GitLabAppLink) {
	var charts []models.HelmChart
	if err := db.NewSelect().Model(&charts).Where("app_id = ? AND source = ?", link.AppID, models.HelmSourceGit).Scan(ctx); err != nil {
		log.WithError(err).WithField("appId", link.AppID).Warn("Helm: git charts could not be loaded")
		return
	}
	for _, chart := range charts {
		if err := syncGitChart(ctx, db, provider, link, chart); err != nil {
			log.WithError(err).WithFields(log.Fields{"appId": link.AppID, "chart": chart.Name}).Warn("Helm: git chart could not be packaged")
		}
	}
}

func syncGitChart(ctx context.Context, db *bun.DB, provider gitlabsync.ProviderRuntime, link models.GitLabAppLink, chart models.HelmChart) error {
	settings, err := LoadSettings(ctx, db)
	if err != nil {
		return err
	}
	data, info, warnings, err := BuildGitChartPackage(ctx, gitlabsync.NewFileReader(provider), link, chart.GitPath,
		NewUpstreamClientWithAuth(NewUpstreamClient(settings, true), "", ""))
	if err != nil {
		saveStatus(ctx, db, &chart, nil, err)
		return err
	}
	version, _, err := publishPackage(ctx, db, chart, data, info, warnings, true)
	if err != nil {
		saveStatus(ctx, db, &chart, nil, err)
		return err
	}
	if chart.SourceName != info.Name {
		chart.SourceName = info.Name
		_, _ = db.NewUpdate().Model(&chart).Column("source_name").WherePK().Exec(ctx)
	}
	saveStatus(ctx, db, &chart, version.Warnings, nil)
	return nil
}

// BuildGitChartPackage reads the chart directory gitPath from the linked
// repository, applies .helmignore, vendors missing dependencies (downloading
// them with client, or reading file:// ones from the repository) and packages
// the chart. Dependencies that cannot be resolved become warnings.
func BuildGitChartPackage(ctx context.Context, reader gitlabsync.RepositoryFileReader, link models.GitLabAppLink, gitPath string, client *UpstreamClient) ([]byte, ChartInfo, []string, error) {
	var totalBytes int64
	var totalFiles int

	loadDir := func(ctx context.Context, dir string) (map[string][]byte, error) {
		dir = strings.Trim(dir, "/")
		paths, err := reader.ListFiles(ctx, link.ProjectPath, link.Branch, dir)
		if err != nil {
			if gitlabsync.IsNotFound(err) {
				return nil, fmt.Errorf("das Verzeichnis %s wurde im Repository nicht gefunden", displayDir(dir))
			}
			return nil, err
		}
		if len(paths) == 0 {
			return nil, fmt.Errorf("das Verzeichnis %s ist leer oder existiert nicht", displayDir(dir))
		}
		prefix := ""
		if dir != "" {
			prefix = dir + "/"
		}
		ignore := HelmIgnore{}
		for _, candidate := range paths {
			if candidate == prefix+".helmignore" {
				content, err := reader.ReadFile(ctx, link.ProjectPath, link.Branch, candidate)
				if err != nil {
					return nil, err
				}
				ignore = ParseHelmIgnore(string(content))
			}
		}
		files := map[string][]byte{}
		for _, candidate := range paths {
			relative := strings.TrimPrefix(candidate, prefix)
			if relative == ".helmignore" || ignore.Ignored(relative) {
				continue
			}
			totalFiles++
			if totalFiles > maxGitChartFiles {
				return nil, fmt.Errorf("das Chart enthält mehr als %d Dateien", maxGitChartFiles)
			}
			content, err := reader.ReadFile(ctx, link.ProjectPath, link.Branch, candidate)
			if err != nil {
				return nil, fmt.Errorf("%s konnte nicht gelesen werden: %w", candidate, err)
			}
			totalBytes += int64(len(content))
			if totalBytes > maxGitChartBytes {
				return nil, errors.New("das Chart ist größer als 20 MB")
			}
			files[relative] = content
		}
		return files, nil
	}

	files, err := loadDir(ctx, gitPath)
	if err != nil {
		return nil, ChartInfo{}, nil, err
	}
	chartYAML, ok := files["Chart.yaml"]
	if !ok {
		return nil, ChartInfo{}, nil, fmt.Errorf("unter %s liegt kein Chart.yaml", displayDir(gitPath))
	}
	info, err := ParseChartYAML(chartYAML)
	if err != nil {
		return nil, ChartInfo{}, nil, err
	}
	if info.APIVersion == "v1" && len(info.Dependencies) == 0 {
		if requirements, ok := files["requirements.yaml"]; ok {
			var deps struct {
				Dependencies []ChartDependency `yaml:"dependencies"`
			}
			if err := yaml.Unmarshal(requirements, &deps); err == nil {
				info.Dependencies = deps.Dependencies
			}
		}
	}

	resolver := DependencyResolver{Client: client, LoadLocal: loadDir, ChartDir: strings.Trim(gitPath, "/")}
	warnings := resolver.Resolve(ctx, files, info)

	data, err := PackageFiles(info.Name, files)
	if err != nil {
		return nil, ChartInfo{}, nil, err
	}
	return data, info, warnings, nil
}

// RefreshUpstream reads the upstream version list and records new versions.
// Packages are downloaded later, on first pull.
func RefreshUpstream(ctx context.Context, db *bun.DB, chart models.HelmChart) error {
	settings, err := LoadSettings(ctx, db)
	if err != nil {
		return err
	}
	client, err := upstreamClientFor(settings, chart)
	if err != nil {
		saveStatus(ctx, db, &chart, nil, err)
		return err
	}
	ref, err := ParseUpstreamRef(chart.UpstreamRef, chart.UpstreamChart)
	if err != nil {
		saveStatus(ctx, db, &chart, nil, err)
		return err
	}

	var existing []models.HelmChartVersion
	if err := db.NewSelect().Model(&existing).Column("version").Where("chart_id = ?", chart.ID).Scan(ctx); err != nil {
		return err
	}
	known := make(map[string]bool, len(existing))
	for _, version := range existing {
		known[version.Version] = true
	}

	versions, warnings, err := client.ListVersions(ctx, ref, VersionFilter{Constraint: chart.VersionConstraint, IncludePrerelease: chart.IncludePrerelease}, known)
	if err != nil {
		saveStatus(ctx, db, &chart, nil, err)
		return err
	}
	if len(versions) == 0 {
		warnings = append(warnings, "Upstream hat keine Version, die zum Filter passt.")
	}

	now := time.Now().UTC()
	for _, upstream := range versions {
		if known[upstream.Version] {
			continue
		}
		metadata := upstream.Metadata
		if metadata == nil {
			metadata = map[string]any{}
		}
		created := upstream.Created
		if created.IsZero() {
			created = now
		}
		version := models.HelmChartVersion{
			ID:          uuid.New(),
			ChartID:     chart.ID,
			Version:     upstream.Version,
			AppVersion:  upstream.AppVersion,
			Description: upstream.Description,
			Digest:      upstream.Digest,
			SizeBytes:   upstream.Size,
			UpstreamURL: upstream.URL,
			Metadata:    metadata,
			Warnings:    []string{},
			CreatedAt:   created,
			UpdatedAt:   now,
		}
		if _, err := db.NewInsert().Model(&version).On("CONFLICT (chart_id, version) DO NOTHING").Exec(ctx); err != nil {
			saveStatus(ctx, db, &chart, nil, err)
			return err
		}
	}
	if chart.SourceName != ref.ChartName() {
		chart.SourceName = ref.ChartName()
		_, _ = db.NewUpdate().Model(&chart).Column("source_name").WherePK().Exec(ctx)
	}
	saveStatus(ctx, db, &chart, warnings, nil)
	return nil
}

func upstreamClientFor(settings models.HelmSettings, chart models.HelmChart) (*UpstreamClient, error) {
	password := ""
	if chart.UpstreamPasswordEncrypted != "" {
		decrypted, err := aifunc.DecryptProviderToken(config.Config, chart.UpstreamPasswordEncrypted, chart.UpstreamPasswordNonce, chart.UpstreamPasswordKeyVer)
		if err != nil {
			return nil, fmt.Errorf("Upstream-Passwort konnte nicht entschlüsselt werden: %w", err)
		}
		password = decrypted
	}
	return NewUpstreamClientWithAuth(NewUpstreamClient(settings, chart.UseProxy), chart.UpstreamUsername, password), nil
}

var cacheLocks sync.Map

// EnsureCached returns the local file of a version, downloading an upstream
// version on first use.
func EnsureCached(ctx context.Context, db *bun.DB, chart models.HelmChart, version models.HelmChartVersion) (string, error) {
	if version.StoragePath != "" {
		full, err := PackagePath(dataPath(), version.StoragePath)
		if err == nil {
			if _, statErr := os.Stat(full); statErr == nil {
				return full, nil
			}
		}
	}
	if chart.Source != models.HelmSourceUpstream || version.UpstreamURL == "" {
		return "", ErrNotCached
	}

	lockValue, _ := cacheLocks.LoadOrStore(version.ID, &sync.Mutex{})
	lock := lockValue.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()

	// Another request may have cached it while this one waited.
	var current models.HelmChartVersion
	if err := db.NewSelect().Model(&current).Where("id = ?", version.ID).Scan(ctx); err != nil {
		return "", err
	}
	if current.StoragePath != "" {
		if full, err := PackagePath(dataPath(), current.StoragePath); err == nil {
			if _, statErr := os.Stat(full); statErr == nil {
				return full, nil
			}
		}
	}

	settings, err := LoadSettings(ctx, db)
	if err != nil {
		return "", err
	}
	client, err := upstreamClientFor(settings, chart)
	if err != nil {
		return "", err
	}
	data, err := client.Download(ctx, current.UpstreamURL, current.Digest)
	if err != nil {
		return "", fmt.Errorf("Chart %s %s konnte nicht von Upstream geladen werden: %w", chart.Name, current.Version, err)
	}
	if _, err := InspectPackage(data); err != nil {
		return "", fmt.Errorf("Upstream lieferte kein gültiges Chart: %w", err)
	}
	relative, err := storePackage(dataPath(), chart.ID, current.Version, data)
	if err != nil {
		return "", err
	}
	current.StoragePath = relative
	current.SizeBytes = int64(len(data))
	current.Digest = Digest(data)
	current.UpdatedAt = time.Now().UTC()
	if _, err := db.NewUpdate().Model(&current).Column("storage_path", "size_bytes", "digest", "updated_at").WherePK().Exec(ctx); err != nil {
		return "", err
	}
	return PackagePath(dataPath(), relative)
}

// DeleteChart removes a chart, its versions and its files.
func DeleteChart(ctx context.Context, db bun.IDB, chart models.HelmChart) error {
	if _, err := db.NewDelete().Model((*models.HelmChart)(nil)).Where("id = ?", chart.ID).Exec(ctx); err != nil {
		return err
	}
	RemoveChartFiles(dataPath(), chart.ID)
	return nil
}

// DeleteVersion removes one version and its file.
func DeleteVersion(ctx context.Context, db bun.IDB, version models.HelmChartVersion) error {
	if _, err := db.NewDelete().Model((*models.HelmChartVersion)(nil)).Where("id = ?", version.ID).Exec(ctx); err != nil {
		return err
	}
	removePackage(dataPath(), version.StoragePath)
	return nil
}

// RemoveAppChartFiles deletes packages of app-owned charts before CASCADE.
// Independently owned registry charts are detached by the app deletion trigger.
func RemoveAppChartFiles(ctx context.Context, db bun.IDB, appID string) {
	var charts []models.HelmChart
	if err := db.NewSelect().Model(&charts).Column("id").Where("app_id = ? AND oci_repository IS NULL", appID).Scan(ctx); err != nil {
		return
	}
	for _, chart := range charts {
		RemoveChartFiles(dataPath(), chart.ID)
	}
}

func saveStatus(ctx context.Context, db bun.IDB, chart *models.HelmChart, warnings []string, failure error) {
	// Persist the outcome even when the refresh has exhausted its time budget.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	chart.LastRefreshedAt = now
	chart.UpdatedAt = now
	chart.LastRefreshStatus = statusFor(warnings, failure)
	chart.LastRefreshWarnings = nonNil(warnings)
	chart.LastRefreshError = ""
	if failure != nil {
		chart.LastRefreshError = failure.Error()
	}
	if _, err := db.NewUpdate().Model(chart).
		Column("last_refreshed_at", "last_refresh_status", "last_refresh_error", "last_refresh_warnings", "updated_at").
		WherePK().Exec(ctx); err != nil {
		log.WithError(err).WithField("chart", chart.Name).Warn("Helm: chart status could not be saved")
	}
}

func statusFor(warnings []string, failure error) string {
	switch {
	case failure != nil:
		return StatusError
	case len(warnings) > 0:
		return StatusWarning
	default:
		return StatusSuccess
	}
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func displayDir(dir string) string {
	if strings.Trim(dir, "/") == "" {
		return "/"
	}
	return dir
}

const schedulerTick = time.Minute

// StartScheduler refreshes upstream charts in the background at the interval
// from the Helm settings.
func StartScheduler(ctx context.Context, db *bun.DB) {
	ticker := time.NewTicker(schedulerTick)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runScheduledRefreshes(ctx, db)
			}
		}
	}()
}

func runScheduledRefreshes(ctx context.Context, db *bun.DB) {
	settings, err := LoadSettings(ctx, db)
	if err != nil || !settings.Enabled {
		return
	}
	interval := time.Duration(settings.UpstreamRefreshMinutes) * time.Minute
	if interval <= 0 {
		return
	}
	var charts []models.HelmChart
	err = db.NewSelect().Model(&charts).
		Where("source = ?", models.HelmSourceUpstream).
		Where("last_refreshed_at IS NULL OR last_refreshed_at < ?", time.Now().UTC().Add(-interval)).
		Limit(20).
		Scan(ctx)
	if err != nil {
		log.WithError(err).Warn("Helm scheduler: charts could not be loaded")
		return
	}
	for _, chart := range charts {
		if ChartRefreshRunning(chart) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if err := RefreshUpstream(refreshCtx, db, chart); err != nil {
			log.WithError(err).WithField("chart", chart.Name).Warn("Helm scheduler: upstream refresh failed")
		}
		cancel()
	}
}
