package apps

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/httperror"
	"justapps-backend/middlewares"
	"justapps-backend/pkg/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
)

// helmViewer is the caller of a Helm repository endpoint: a user, a Space
// service account or an anonymous client.
type helmViewer struct {
	id             uuid.UUID
	role           string
	hasViewer      bool
	editorIDs      map[string]struct{}
	serviceAccount *models.SpaceServiceAccount
}

// serviceAccountViewer sees what a member of its Space sees. It has no role
// and owns nothing, so it never gets personal charts or app edit rights.
func serviceAccountViewer(account models.SpaceServiceAccount) helmViewer {
	return helmViewer{
		id:             account.ID,
		hasViewer:      true,
		editorIDs:      map[string]struct{}{"space:" + account.SpaceID.String(): {}},
		serviceAccount: &account,
	}
}

// canPush reports whether the caller's credentials allow publishing at all.
// Users are limited by their app and chart rights only.
func (viewer helmViewer) canPush() bool {
	return viewer.serviceAccount == nil || viewer.serviceAccount.CanPush()
}

// auditActor is the audit log identity of the caller.
func (viewer helmViewer) auditActor() string {
	if viewer.serviceAccount != nil {
		return "service-account:" + viewer.serviceAccount.ID.String()
	}
	return viewer.id.String()
}

// helmServiceAccount returns the service account HelmAuth authenticated.
func helmServiceAccount(c *gin.Context) (models.SpaceServiceAccount, bool) {
	value, exists := c.Get(middlewares.HelmServiceAccountKey)
	if !exists {
		return models.SpaceServiceAccount{}, false
	}
	account, ok := value.(models.SpaceServiceAccount)
	return account, ok
}

// loadHelmViewer checks that chart hosting is on and the caller may use the
// store. An anonymous caller of a store that requires login gets a Basic
// challenge, which makes Helm prompt for (or send) credentials.
func loadHelmViewer(c *gin.Context, db *bun.DB) (helmViewer, models.HelmSettings, bool) {
	settings, err := helmcharts.LoadSettings(c.Request.Context(), db)
	if err != nil {
		httperror.InternalServerError(c, "Helm-Einstellungen konnten nicht geladen werden", err)
		return helmViewer{}, settings, false
	}
	if !settings.Enabled {
		httperror.StatusNotFound(c, "Das Helm-Repository ist deaktiviert", nil)
		return helmViewer{}, settings, false
	}

	if account, ok := helmServiceAccount(c); ok {
		return serviceAccountViewer(account), settings, true
	}
	viewer := helmViewer{editorIDs: map[string]struct{}{}}
	viewer.id, viewer.role, viewer.hasViewer = getViewerContext(c)
	if !viewer.hasViewer {
		requireAuth, err := storeRequiresAuth(c, db)
		if err != nil {
			httperror.InternalServerError(c, "Failed to load platform settings", err)
			return helmViewer{}, settings, false
		}
		if requireAuth {
			helmChallenge(c)
			return helmViewer{}, settings, false
		}
		return viewer, settings, true
	}
	viewer.editorIDs, err = loadEditorAppIDs(c.Request.Context(), db, viewer.id)
	if err != nil {
		httperror.InternalServerError(c, "App-Berechtigungen konnten nicht geladen werden", err)
		return helmViewer{}, settings, false
	}
	return viewer, settings, true
}

func storeRequiresAuth(c *gin.Context, db *bun.DB) (bool, error) {
	var settings models.PlatformSettings
	err := db.NewSelect().Model(&settings).Where("id = ?", "default").Scan(c.Request.Context())
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return settings.RequireAuthForAppStore, err
}

func helmChallenge(c *gin.Context) {
	c.Header("WWW-Authenticate", middlewares.HelmRealm)
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Anmeldung erforderlich. Verwenden Sie `helm repo add --username <name> --password <JustApps-Token>`."})
}

// helmNotVisible answers for a chart or app the caller cannot see: anonymous
// callers are asked to log in, logged-in callers get a 404.
func helmNotVisible(c *gin.Context, viewer helmViewer) {
	if !viewer.hasViewer {
		helmChallenge(c)
		return
	}
	httperror.StatusNotFound(c, "Chart nicht gefunden", nil)
}

func (viewer helmViewer) canView(app models.Apps) bool {
	normalizeAppModelStatus(&app)
	return canViewApp(app, viewer.id, viewer.role, viewer.hasViewer, viewer.editorIDs)
}

// helmRepoBaseURL is the absolute URL of the Helm repository.
func helmRepoBaseURL(c *gin.Context, settings models.HelmSettings) string {
	base := strings.TrimRight(strings.TrimSpace(settings.PublicBaseURL), "/")
	if base == "" {
		scheme := "http"
		if c.Request.TLS != nil {
			scheme = "https"
		}
		if forwarded := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Proto"), ",")[0]); forwarded != "" {
			scheme = forwarded
		}
		host := c.Request.Host
		if forwarded := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Host"), ",")[0]); forwarded != "" {
			host = forwarded
		}
		base = scheme + "://" + host
	}
	return base + "/api/v1/helm"
}

func helmAppRepoURL(repoURL, appID string) string {
	return repoURL + "/apps/" + appID
}

// canViewChart applies the same read rule as the OCI registry. A chart
// without an app is visible to its managers and, when it is a public
// personal chart, to everyone who may use the store. A chart with an app
// follows the app's visibility; a Space chart additionally needs Space access
// while its app is still in a Space.
func (viewer helmViewer) canViewChart(chart models.HelmChart, app *models.Apps) bool {
	if chart.AppID == "" {
		if chart.OCIRepository == "" {
			return false
		}
		return registryChartManager(viewer, chart.RegistryOwnerID, chart.RegistrySpaceID) ||
			(chart.RegistryPublic && chart.RegistrySpaceID == uuid.Nil)
	}
	if app == nil || !viewer.canView(*app) {
		return false
	}
	return viewer.canReadSpaceChart(chart, app)
}

// canReadSpaceChart decides whether a Space chart may be read. Its Space
// manages it, but once its app is published (left the Space) everyone who
// may see the app may read it. Managing and pushing stay with the Space.
func (viewer helmViewer) canReadSpaceChart(chart models.HelmChart, app *models.Apps) bool {
	if chart.RegistrySpaceID == uuid.Nil || registryChartManager(viewer, chart.RegistryOwnerID, chart.RegistrySpaceID) {
		return true
	}
	return app != nil && chart.AppID != "" && app.ID == chart.AppID && app.SpaceID == nil && viewer.canView(*app)
}

// visibleCharts filters charts down to those the viewer can see.
func visibleCharts(c *gin.Context, db *bun.DB, viewer helmViewer, charts []helmcharts.ChartWithVersions) ([]helmcharts.ChartWithVersions, error) {
	if len(charts) == 0 {
		return charts, nil
	}
	appIDs := make([]string, 0, len(charts))
	seen := map[string]struct{}{}
	for _, item := range charts {
		if item.Chart.AppID == "" {
			continue
		}
		if _, ok := seen[item.Chart.AppID]; !ok {
			seen[item.Chart.AppID] = struct{}{}
			appIDs = append(appIDs, item.Chart.AppID)
		}
	}
	apps := map[string]*models.Apps{}
	if len(appIDs) > 0 {
		var appList []models.Apps
		if err := db.NewSelect().Model(&appList).Where("id IN (?)", bun.In(appIDs)).Scan(c.Request.Context()); err != nil {
			return nil, err
		}
		for index := range appList {
			apps[appList[index].ID] = &appList[index]
		}
	}
	result := make([]helmcharts.ChartWithVersions, 0, len(charts))
	for _, item := range charts {
		if viewer.canViewChart(item.Chart, apps[item.Chart.AppID]) {
			result = append(result, item)
		}
	}
	return result, nil
}

func writeIndex(c *gin.Context, charts []helmcharts.ChartWithVersions, repoURL string) {
	index, err := helmcharts.BuildIndex(charts, repoURL, time.Now())
	if err != nil {
		httperror.InternalServerError(c, "index.yaml konnte nicht erzeugt werden", err)
		return
	}
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "application/x-yaml; charset=utf-8", index)
}

// ServeHelmIndex serves the index.yaml with every chart the caller can see.
func ServeHelmIndex(c *gin.Context, db *bun.DB) {
	viewer, settings, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}
	charts, err := helmcharts.LoadAllCharts(c.Request.Context(), db)
	if err != nil {
		httperror.InternalServerError(c, "Charts konnten nicht geladen werden", err)
		return
	}
	charts, err = visibleCharts(c, db, viewer, charts)
	if err != nil {
		httperror.InternalServerError(c, "Charts konnten nicht geladen werden", err)
		return
	}
	writeIndex(c, charts, helmRepoBaseURL(c, settings))
}

// ServeAppHelmIndex serves an index.yaml with only one app's charts.
func ServeAppHelmIndex(c *gin.Context, db *bun.DB) {
	viewer, settings, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}
	var app models.Apps
	if err := db.NewSelect().Model(&app).Where("id = ?", c.Param("appId")).Scan(c.Request.Context()); err != nil || !viewer.canView(app) {
		helmNotVisible(c, viewer)
		return
	}
	charts, err := helmcharts.LoadAppCharts(c.Request.Context(), db, app.ID)
	if err != nil {
		httperror.InternalServerError(c, "Charts konnten nicht geladen werden", err)
		return
	}
	charts, err = visibleCharts(c, db, viewer, charts)
	if err != nil {
		httperror.InternalServerError(c, "Charts konnten nicht geladen werden", err)
		return
	}
	writeIndex(c, charts, helmRepoBaseURL(c, settings))
}

// ServeHelmChartPackage serves /charts/:name/:file where file is
// "<name>-<version>.tgz". Upstream versions are fetched and cached on first
// download.
func ServeHelmChartPackage(c *gin.Context, db *bun.DB) {
	viewer, _, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	chart, err := helmcharts.FindChartByName(ctx, db, c.Param("name"))
	if err != nil {
		helmNotVisible(c, viewer)
		return
	}
	var app *models.Apps
	if chart.AppID != "" {
		var loaded models.Apps
		if err := db.NewSelect().Model(&loaded).Where("id = ?", chart.AppID).Scan(ctx); err == nil {
			app = &loaded
		}
	}
	if !viewer.canViewChart(chart, app) {
		helmNotVisible(c, viewer)
		return
	}

	file := c.Param("file")
	prefix := strings.ToLower(chart.Name) + "-"
	if !strings.HasSuffix(file, ".tgz") || !strings.HasPrefix(strings.ToLower(file), prefix) {
		httperror.StatusNotFound(c, "Chart-Version nicht gefunden", nil)
		return
	}
	versionName := strings.TrimSuffix(file[len(prefix):], ".tgz")

	var version models.HelmChartVersion
	if err := db.NewSelect().Model(&version).Where("chart_id = ? AND version = ?", chart.ID, versionName).Scan(ctx); err != nil {
		httperror.StatusNotFound(c, "Chart-Version nicht gefunden", err)
		return
	}
	path, err := helmcharts.EnsureCached(ctx, db, chart, version)
	if err != nil {
		if errors.Is(err, helmcharts.ErrNotCached) {
			httperror.StatusNotFound(c, "Chart-Paket nicht gefunden", err)
			return
		}
		log.WithError(err).WithField("chart", chart.Name).Warn("Helm: chart could not be served")
		httperror.StatusBadGateway(c, err.Error(), err)
		return
	}
	c.Header("Content-Disposition", `attachment; filename="`+chart.Name+"-"+version.Version+`.tgz"`)
	c.Header("Content-Type", "application/gzip")
	c.File(path)
}
