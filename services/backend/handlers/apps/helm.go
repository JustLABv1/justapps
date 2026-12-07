package apps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"justapps-backend/config"
	aifunc "justapps-backend/functions/ai"
	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/httperror"
	"justapps-backend/pkg/audit"
	"justapps-backend/pkg/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/driver/pgdriver"
)

type helmChartRequest struct {
	Source            string `json:"source"`
	Name              string `json:"name"`
	GitPath           string `json:"gitPath"`
	UpstreamRef       string `json:"upstreamRef"`
	UpstreamChart     string `json:"upstreamChart"`
	UpstreamUsername  string `json:"upstreamUsername"`
	UpstreamPassword  string `json:"upstreamPassword"`
	ClearPassword     bool   `json:"clearPassword"`
	VersionConstraint string `json:"versionConstraint"`
	IncludePrerelease bool   `json:"includePrerelease"`
	UseProxy          *bool  `json:"useProxy"`
}

// GetAppHelm returns an app's charts, versions and the repository URLs.
func GetAppHelm(c *gin.Context, db *bun.DB) {
	if !ensureAppStoreAccess(c, db) {
		return
	}
	viewerID, viewerRole, hasViewer := getViewerContext(c)
	app, ok := loadGitLabViewableApp(c, db, c.Param("id"), viewerID, viewerRole, hasViewer)
	if !ok {
		return
	}
	canManage := false
	if hasViewer {
		isEditor, err := isEditorForApp(c.Request.Context(), db, app.ID, viewerID)
		if err != nil {
			httperror.InternalServerError(c, "App-Berechtigungen konnten nicht geladen werden", err)
			return
		}
		if permissions := appViewerPermissions(app, viewerID, viewerRole, true, isEditor); permissions != nil {
			canManage = permissions.CanEdit
		}
	}
	response, err := buildHelmAppResponse(c, db, app, canManage)
	if err != nil {
		httperror.InternalServerError(c, "Helm-Charts konnten nicht geladen werden", err)
		return
	}
	c.JSON(http.StatusOK, response)
}

func buildHelmAppResponse(c *gin.Context, db *bun.DB, app models.Apps, canManage bool) (models.HelmAppResponse, error) {
	ctx := c.Request.Context()
	settings, err := helmcharts.LoadSettings(ctx, db)
	if err != nil {
		return models.HelmAppResponse{}, err
	}
	requireAuth, err := storeRequiresAuth(c, db)
	if err != nil {
		return models.HelmAppResponse{}, err
	}
	charts, err := helmcharts.LoadAppCharts(ctx, db, app.ID)
	if err != nil {
		return models.HelmAppResponse{}, err
	}
	gitLinked, err := db.NewSelect().Model((*models.GitLabAppLink)(nil)).Where("app_id = ?", app.ID).Exists(ctx)
	if err != nil {
		return models.HelmAppResponse{}, err
	}

	repoURL := helmRepoBaseURL(c, settings)
	registryURL, err := url.Parse(repoURL)
	if err != nil {
		return models.HelmAppResponse{}, fmt.Errorf("invalid Helm public URL: %w", err)
	}
	response := models.HelmAppResponse{
		Enabled:      settings.Enabled,
		OCIRepoURL:   "oci://" + registryURL.Host + "/apps/" + app.ID,
		RepoURL:      repoURL,
		AppRepoURL:   helmAppRepoURL(repoURL, app.ID),
		RequiresAuth: requireAuth || app.SpaceID != nil || app.IsHidden || isDraftApp(app),
		CanManage:    canManage,
		GitLinked:    gitLinked,
		Charts:       make([]models.HelmChartResponse, 0, len(charts)),
	}
	for _, item := range charts {
		chart := item.Chart
		viewerID, role, authenticated := getViewerContext(c)
		registryManage, err := registryChartManageAccess(ctx, db, chart, viewerID, role, authenticated)
		if err != nil {
			return models.HelmAppResponse{}, err
		}
		// Space charts stay private while the app is in a Space; after the app
		// is published they are shown like the app, but managed by the Space.
		if chart.RegistrySpaceID != uuid.Nil && !registryManage && app.SpaceID != nil {
			continue
		}

		if chart.LastRefreshWarnings == nil {
			chart.LastRefreshWarnings = []string{}
		}
		if !canManage {
			// Viewers need the chart, not how it is sourced.
			chart.UpstreamUsername = ""
			chart.LastRefreshError = ""
			chart.LastRefreshWarnings = []string{}
		}
		entry := models.HelmChartResponse{
			CanManage:          canManage && registryManage,
			HelmChart:          chart,
			PasswordConfigured: canManage && chart.UpstreamPasswordEncrypted != "",
			Versions:           make([]models.HelmChartVersionSummary, 0, len(item.Versions)),
		}
		for _, version := range item.Versions {
			warnings := version.Warnings
			if warnings == nil || !canManage {
				warnings = []string{}
			}
			entry.Versions = append(entry.Versions, models.HelmChartVersionSummary{
				OCI:         len(version.OCIManifest) > 0,
				Version:     version.Version,
				AppVersion:  version.AppVersion,
				Description: version.Description,
				Digest:      version.Digest,
				SizeBytes:   version.SizeBytes,
				Cached:      version.StoragePath != "",
				Warnings:    warnings,
				CreatedAt:   version.CreatedAt,
			})
		}
		response.Charts = append(response.Charts, entry)
	}
	return response, nil
}

// requireHelmEditorAccess loads the app and checks that the caller may edit it.
func requireHelmEditorAccess(c *gin.Context, db *bun.DB) (models.Apps, uuid.UUID, bool) {
	viewerID, viewerRole, ok := getRequiredViewerContext(c)
	if !ok {
		return models.Apps{}, uuid.Nil, false
	}
	app, ok := loadGitLabViewableApp(c, db, c.Param("id"), viewerID, viewerRole, true)
	if !ok {
		return models.Apps{}, uuid.Nil, false
	}
	isEditor, err := isEditorForApp(c.Request.Context(), db, app.ID, viewerID)
	if err != nil {
		httperror.InternalServerError(c, "App-Berechtigungen konnten nicht geladen werden", err)
		return models.Apps{}, uuid.Nil, false
	}
	permissions := appViewerPermissions(app, viewerID, viewerRole, true, isEditor)
	if permissions == nil || !permissions.CanEdit {
		httperror.Forbidden(c, "Sie dürfen die Helm-Charts dieser App nicht bearbeiten", errors.New("not allowed to edit app"))
		return models.Apps{}, uuid.Nil, false
	}
	settings, err := helmcharts.LoadSettings(c.Request.Context(), db)
	if err != nil {
		httperror.InternalServerError(c, "Helm-Einstellungen konnten nicht geladen werden", err)
		return models.Apps{}, uuid.Nil, false
	}
	if !settings.Enabled {
		httperror.Forbidden(c, "Das Helm-Repository ist deaktiviert", errors.New("helm disabled"))
		return models.Apps{}, uuid.Nil, false
	}
	return app, viewerID, true
}

func respondHelmApp(c *gin.Context, db *bun.DB, app models.Apps) {
	response, err := buildHelmAppResponse(c, db, app, true)
	if err != nil {
		httperror.InternalServerError(c, "Helm-Charts konnten nicht geladen werden", err)
		return
	}
	c.JSON(http.StatusOK, response)
}

func loadAppChart(c *gin.Context, db *bun.DB, app models.Apps) (models.HelmChart, bool) {
	chartID, err := uuid.Parse(c.Param("chartId"))
	if err != nil {
		httperror.StatusNotFound(c, "Chart nicht gefunden", err)
		return models.HelmChart{}, false
	}
	var chart models.HelmChart
	if err := db.NewSelect().Model(&chart).Where("id = ? AND app_id = ?", chartID, app.ID).Scan(c.Request.Context()); err != nil {
		httperror.StatusNotFound(c, "Chart nicht gefunden", err)
		return models.HelmChart{}, false
	}
	viewerID, role, authenticated := getViewerContext(c)
	allowed, err := registryChartManageAccess(c.Request.Context(), db, chart, viewerID, role, authenticated)
	if err != nil {
		httperror.InternalServerError(c, "Chart-Berechtigungen konnten nicht geladen werden", err)
		return models.HelmChart{}, false
	}
	if !allowed {
		httperror.Forbidden(c, "Nur Chart-Besitzer oder Space-Mitglieder dürfen dieses Chart bearbeiten", nil)
		return models.HelmChart{}, false
	}
	if helmcharts.ChartRefreshRunning(chart) {
		httperror.StatusConflict(c, "Das Chart wird gerade aktualisiert; bitte warten Sie auf den Abschluss", errors.New("chart refresh in progress"))
		return models.HelmChart{}, false
	}
	return chart, true
}

// UploadAppHelmChart accepts a packaged chart (multipart field "file") and an
// optional "name" alias for a new chart.
func UploadAppHelmChart(c *gin.Context, db *bun.DB) {
	app, userID, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	settings, err := helmcharts.LoadSettings(c.Request.Context(), db)
	if err != nil {
		httperror.InternalServerError(c, "Helm-Einstellungen konnten nicht geladen werden", err)
		return
	}
	maxBytes := int64(settings.MaxUploadMB) * 1024 * 1024
	if maxBytes <= 0 {
		maxBytes = 10 * 1024 * 1024
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes+1024*1024)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		httperror.StatusBadRequest(c, fmt.Sprintf("Keine Datei erhalten oder größer als %d MB (Feldname: file)", maxBytes/1024/1024), err)
		return
	}
	defer file.Close()
	if header.Size > maxBytes {
		httperror.StatusBadRequest(c, fmt.Sprintf("Das Chart ist größer als %d MB", maxBytes/1024/1024), errors.New("file too large"))
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		httperror.StatusBadRequest(c, "Die Datei konnte nicht gelesen werden", err)
		return
	}
	if int64(len(data)) > maxBytes {
		httperror.StatusBadRequest(c, fmt.Sprintf("Das Chart ist größer als %d MB", maxBytes/1024/1024), errors.New("file too large"))
		return
	}

	result, err := helmcharts.UploadPackage(c.Request.Context(), db, app.ID, data, strings.TrimSpace(c.PostForm("name")))
	if err != nil {
		switch {
		case errors.Is(err, helmcharts.ErrVersionExists), errors.Is(err, helmcharts.ErrNameTaken):
			httperror.StatusConflict(c, err.Error(), err)
		default:
			httperror.StatusBadRequest(c, err.Error(), err)
		}
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.upload", fmt.Sprintf("uploaded helm chart %s %s for app %s (%s)", result.Chart.Name, result.Version.Version, app.Name, app.ID))
	respondHelmApp(c, db, app)
}

// CreateAppHelmChart adds a git or upstream chart and starts its initial refresh.
func CreateAppHelmChart(c *gin.Context, db *bun.DB) {
	app, userID, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	var req helmChartRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httperror.StatusBadRequest(c, "Ungültige Chart-Angaben", err)
		return
	}
	now := time.Now().UTC()
	chart := models.HelmChart{
		ID:                  uuid.New(),
		AppID:               app.ID,
		Source:              strings.TrimSpace(req.Source),
		UseProxy:            true,
		LastRefreshStatus:   helmcharts.StatusNever,
		LastRefreshWarnings: []string{},
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if chart.Source != models.HelmSourceGit && chart.Source != models.HelmSourceUpstream {
		httperror.StatusBadRequest(c, "Quelle muss git oder upstream sein; Pakete werden über den Upload hinzugefügt", errors.New("invalid source"))
		return
	}
	if !applyHelmChartRequest(c, db, app, &chart, req) {
		return
	}
	if _, err := db.NewInsert().Model(&chart).Exec(c.Request.Context()); err != nil {
		if isUniqueViolation(err) {
			httperror.StatusConflict(c, helmcharts.ErrNameTaken.Error(), err)
			return
		}
		httperror.InternalServerError(c, "Chart konnte nicht gespeichert werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.create", fmt.Sprintf("added %s helm chart %s for app %s (%s)", chart.Source, chart.Name, app.Name, app.ID))
	if err := helmcharts.StartChartRefresh(c.Request.Context(), db, chart); err != nil {
		httperror.InternalServerError(c, "Chart-Abgleich konnte nicht gestartet werden", err)
		return
	}
	respondHelmApp(c, db, app)
}

// UpdateAppHelmChart changes a chart's name or source settings.
func UpdateAppHelmChart(c *gin.Context, db *bun.DB) {
	app, userID, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	chart, ok := loadAppChart(c, db, app)
	if !ok {
		return
	}
	var req helmChartRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httperror.StatusBadRequest(c, "Ungültige Chart-Angaben", err)
		return
	}
	req.Source = chart.Source
	before := chart
	if !applyHelmChartRequest(c, db, app, &chart, req) {
		return
	}
	chart.UpdatedAt = time.Now().UTC()
	if chart.Source != models.HelmSourceUpload {
		chart.LastRefreshStatus = helmcharts.StatusNever
	}
	sourceChanged := before.GitPath != chart.GitPath || before.UpstreamRef != chart.UpstreamRef || before.UpstreamChart != chart.UpstreamChart

	err := db.RunInTx(c.Request.Context(), nil, func(ctx context.Context, tx bun.Tx) error {
		if sourceChanged && chart.Source == models.HelmSourceUpstream {
			// Versions of a different upstream chart no longer belong here.
			if _, err := tx.NewDelete().Model((*models.HelmChartVersion)(nil)).Where("chart_id = ?", chart.ID).Exec(ctx); err != nil {
				return err
			}
		}
		_, err := tx.NewUpdate().Model(&chart).
			Column("name", "git_path", "upstream_ref", "upstream_chart", "upstream_username", "upstream_password_encrypted",
				"upstream_password_nonce", "upstream_password_key_version", "version_constraint", "include_prerelease", "use_proxy", "last_refresh_status", "updated_at").
			WherePK().Exec(ctx)
		return err
	})
	if err != nil {
		if isUniqueViolation(err) {
			httperror.StatusConflict(c, helmcharts.ErrNameTaken.Error(), err)
			return
		}
		httperror.InternalServerError(c, "Chart konnte nicht gespeichert werden", err)
		return
	}
	if sourceChanged && chart.Source == models.HelmSourceUpstream {
		helmcharts.RemoveChartFiles(config.Config.DataPath, chart.ID)
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.update", fmt.Sprintf("updated helm chart %s for app %s (%s)", chart.Name, app.Name, app.ID))
	if chart.Source != models.HelmSourceUpload {
		if err := helmcharts.StartChartRefresh(c.Request.Context(), db, chart); err != nil {
			httperror.InternalServerError(c, "Chart-Abgleich konnte nicht gestartet werden", err)
			return
		}
	}
	respondHelmApp(c, db, app)
}

// DeleteAppHelmChart deletes an app-owned chart or detaches a registry chart.
func DeleteAppHelmChart(c *gin.Context, db *bun.DB) {
	app, userID, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	chart, ok := loadAppChart(c, db, app)
	if !ok {
		return
	}
	if chart.OCIRepository != "" {
		result, err := db.NewUpdate().Model(&chart).Set("app_id = NULL").Set("registry_public = false").Set("updated_at = ?", time.Now().UTC()).WherePK().Where("app_id = ?", app.ID).Exec(c.Request.Context())
		if err != nil {
			httperror.InternalServerError(c, "Chart-Verknüpfung konnte nicht gelöst werden", err)
			return
		}
		affected, err := result.RowsAffected()
		if err != nil || affected == 0 {
			httperror.StatusConflict(c, "Chart-Verknüpfung wurde bereits geändert", err)
			return
		}
		audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.unlink", fmt.Sprintf("unlinked registry chart %s from app %s", chart.ID, app.ID))
		respondHelmApp(c, db, app)
		return
	}

	if err := helmcharts.DeleteChart(c.Request.Context(), db, chart); err != nil {
		httperror.InternalServerError(c, "Chart konnte nicht gelöscht werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.delete", fmt.Sprintf("deleted helm chart %s for app %s (%s)", chart.Name, app.Name, app.ID))
	respondHelmApp(c, db, app)
}

// RefreshAppHelmChart re-reads a chart from git or upstream.
func RefreshAppHelmChart(c *gin.Context, db *bun.DB) {
	app, _, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	chart, ok := loadAppChart(c, db, app)
	if !ok {
		return
	}
	if err := helmcharts.StartChartRefresh(c.Request.Context(), db, chart); err != nil {
		httperror.InternalServerError(c, "Chart-Abgleich konnte nicht gestartet werden", err)
		return
	}
	respondHelmApp(c, db, app)
}

// DeleteAppHelmChartVersion removes one version of a chart.
func DeleteAppHelmChartVersion(c *gin.Context, db *bun.DB) {
	app, userID, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	chart, ok := loadAppChart(c, db, app)
	if !ok {
		return
	}
	var version models.HelmChartVersion
	if err := db.NewSelect().Model(&version).Where("chart_id = ? AND version = ?", chart.ID, c.Param("version")).Scan(c.Request.Context()); err != nil {
		httperror.StatusNotFound(c, "Chart-Version nicht gefunden", err)
		return
	}
	if err := helmcharts.DeleteVersion(c.Request.Context(), db, version); err != nil {
		httperror.InternalServerError(c, "Chart-Version konnte nicht gelöscht werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.delete_version", fmt.Sprintf("deleted helm chart %s %s for app %s (%s)", chart.Name, version.Version, app.Name, app.ID))
	respondHelmApp(c, db, app)
}

// applyHelmChartRequest validates the request and copies it onto chart.
func applyHelmChartRequest(c *gin.Context, db *bun.DB, app models.Apps, chart *models.HelmChart, req helmChartRequest) bool {
	ctx := c.Request.Context()
	if req.UseProxy != nil {
		chart.UseProxy = *req.UseProxy
	}
	name := strings.TrimSpace(req.Name)

	switch chart.Source {
	case models.HelmSourceGit:
		gitPath := strings.Trim(strings.TrimSpace(req.GitPath), "/")
		cleaned := path.Clean("/" + gitPath)
		if gitPath == "" || strings.Contains(gitPath, "..") || cleaned == "/" {
			httperror.StatusBadRequest(c, "Bitte den Pfad des Chart-Verzeichnisses im Repository angeben", errors.New("invalid git path"))
			return false
		}
		linked, err := db.NewSelect().Model((*models.GitLabAppLink)(nil)).Where("app_id = ?", app.ID).Exists(ctx)
		if err != nil {
			httperror.InternalServerError(c, "Repository-Verknüpfung konnte nicht geladen werden", err)
			return false
		}
		if !linked {
			httperror.StatusBadRequest(c, "Verknüpfen Sie zuerst ein Repository mit der App", errors.New("no repository link"))
			return false
		}
		chart.GitPath = strings.TrimPrefix(cleaned, "/")
		if name == "" {
			name = path.Base(chart.GitPath)
		}
	case models.HelmSourceUpstream:
		ref, err := helmcharts.ParseUpstreamRef(req.UpstreamRef, req.UpstreamChart)
		if err != nil {
			httperror.StatusBadRequest(c, err.Error(), err)
			return false
		}
		filter := helmcharts.VersionFilter{Constraint: strings.TrimSpace(req.VersionConstraint)}
		if _, err := helmcharts.ParseConstraint(filter.Constraint); err != nil {
			httperror.StatusBadRequest(c, err.Error(), err)
			return false
		}
		chart.UpstreamRef = strings.TrimRight(strings.TrimSpace(req.UpstreamRef), "/")
		chart.UpstreamChart = strings.TrimSpace(req.UpstreamChart)
		chart.VersionConstraint = filter.Constraint
		chart.IncludePrerelease = req.IncludePrerelease
		chart.UpstreamUsername = strings.TrimSpace(req.UpstreamUsername)
		switch {
		case req.ClearPassword:
			chart.UpstreamPasswordEncrypted, chart.UpstreamPasswordNonce, chart.UpstreamPasswordKeyVer = "", "", ""
		case strings.TrimSpace(req.UpstreamPassword) != "":
			encrypted, nonce, keyVersion, err := aifunc.EncryptProviderToken(config.Config, strings.TrimSpace(req.UpstreamPassword))
			if err != nil {
				httperror.InternalServerError(c, "Upstream-Passwort konnte nicht verschlüsselt werden; ist repository_provider_encryption.secret gesetzt?", err)
				return false
			}
			chart.UpstreamPasswordEncrypted, chart.UpstreamPasswordNonce, chart.UpstreamPasswordKeyVer = encrypted, nonce, keyVersion
		}
		if name == "" {
			name = ref.ChartName()
		}
	}

	if name == "" && chart.Name != "" {
		name = chart.Name
	}
	if err := helmcharts.ValidateChartName(name); err != nil {
		httperror.StatusBadRequest(c, err.Error(), err)
		return false
	}
	taken, err := helmcharts.NameTaken(ctx, db, name, chart.ID)
	if err != nil {
		httperror.InternalServerError(c, "Chart-Name konnte nicht geprüft werden", err)
		return false
	}
	if taken {
		httperror.StatusConflict(c, helmcharts.ErrNameTaken.Error(), helmcharts.ErrNameTaken)
		return false
	}
	chart.Name = name
	return true
}

func isUniqueViolation(err error) bool {
	var pgErr pgdriver.Error
	return errors.As(err, &pgErr) && pgErr.Field('C') == "23505"
}
