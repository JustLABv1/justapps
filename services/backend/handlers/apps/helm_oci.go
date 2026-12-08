package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"justapps-backend/config"
	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/helmoci"
	"justapps-backend/middlewares"
	"justapps-backend/pkg/audit"
	"justapps-backend/pkg/models"
)

// ServeHelmOCI authenticates each Distribution request with the same app-level
// visibility and edit rules as the chart editor. No registry-wide push grant is
// inferred from a successful `helm registry login`.
func ServeHelmOCI(c *gin.Context, db *bun.DB) {
	c.Header("Docker-Distribution-Api-Version", "registry/2.0")
	c.Header("Cache-Control", "private, no-store")
	if c.Request.URL.Path == "/v2/" || c.Request.URL.Path == "/v2" {
		settings, err := helmcharts.LoadSettings(c.Request.Context(), db)
		if err != nil {
			helmoci.Error(c.Writer, 500, "UNKNOWN", "settings unavailable")
			return
		}
		if !settings.Enabled {
			helmoci.Error(c.Writer, 404, "NAME_UNKNOWN", "Helm is disabled")
			return
		}
		_, isServiceAccount := helmServiceAccount(c)
		if _, _, authenticated := getViewerContext(c); !authenticated && !isServiceAccount {
			c.Header("WWW-Authenticate", middlewares.HelmRealm)
			helmoci.Error(c.Writer, 401, "UNAUTHORIZED", "use a JustApps access token as the registry password")
			return
		}
		if c.Request.Method != "GET" && c.Request.Method != "HEAD" {
			helmoci.Error(c.Writer, 405, "UNSUPPORTED", "unsupported method")
			return
		}
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	repo, op, _, ok := helmoci.Route(c.Request.URL.Path)
	if !ok {
		helmoci.Error(c.Writer, 404, "NAME_UNKNOWN", "expected apps/<app-id>/<chart-name>")
		return
	}
	appID, chartName, _ := helmoci.Repository(repo)
	viewer, settings, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}

	store := &helmOCIStore{db: db, appID: appID, name: chartName, viewer: &viewer}
	scope := ""
	canWrite := false
	if appID == "" {
		store.repository, store.ownerID = repo, viewer.id
		if viewer.serviceAccount != nil {
			// Space charts a service account creates have no personal owner.
			store.ownerID = uuid.Nil
		}
		var chart models.HelmChart
		err := db.NewSelect().Model(&chart).Where("oci_repository = ?", repo).Scan(c.Request.Context())
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			helmoci.Error(c.Writer, 500, "UNKNOWN", "chart lookup failed")
			return
		}
		if err == nil {
			store.ownerID, store.spaceID, store.appID = chart.RegistryOwnerID, chart.RegistrySpaceID, chart.AppID
		} else if strings.HasPrefix(repo, "spaces/") {
			spaceID, err := uuid.Parse(strings.Split(repo, "/")[1])
			if err != nil {
				helmoci.Error(c.Writer, 404, "NAME_UNKNOWN", "invalid space")
				return
			}
			exists, err := db.NewSelect().Model((*models.PrivateSpace)(nil)).Where("id = ?", spaceID).Exists(c.Request.Context())
			if err != nil {
				helmoci.Error(c.Writer, 500, "UNKNOWN", "space lookup failed")
				return
			}
			if !exists {
				helmoci.Error(c.Writer, 404, "NAME_UNKNOWN", "space not found")
				return
			}
			store.spaceID = spaceID
		}
		canManage := registryChartManager(viewer, store.ownerID, store.spaceID)
		if store.spaceID != uuid.Nil {
			scope = "space:" + store.spaceID.String()
		} else {
			scope = "user:" + store.ownerID.String()
		}
		if store.appID == "" && !canManage && !(chart.RegistryPublic && chart.RegistrySpaceID == uuid.Nil) {
			if !viewer.hasViewer {
				c.Header("WWW-Authenticate", middlewares.HelmRealm)
				helmoci.Error(c.Writer, 401, "UNAUTHORIZED", "login required")
			} else {
				helmoci.Error(c.Writer, 404, "NAME_UNKNOWN", "chart not found")
			}
			return
		}
		canWrite = canManage && viewer.canPush()
		appID = store.appID
	}
	writing := (c.Request.Method != "GET" && c.Request.Method != "HEAD") || op == "blobs/uploads"
	if appID != "" {
		var app models.Apps
		err := db.NewSelect().Model(&app).Where("id = ?", appID).Scan(c.Request.Context())
		if err != nil || (!viewer.canView(app) && !(store.repository != "" && writing && canWrite)) {
			if !viewer.hasViewer {
				c.Header("WWW-Authenticate", middlewares.HelmRealm)
				helmoci.Error(c.Writer, 401, "UNAUTHORIZED", "login required")
			} else {
				helmoci.Error(c.Writer, 404, "NAME_UNKNOWN", "app not found")
			}
			return
		}
		_, editor := viewer.editorIDs[app.ID]
		permissions := appViewerPermissions(app, viewer.id, viewer.role, viewer.hasViewer, editor)
		appWrite := viewer.hasViewer && viewer.canPush() && permissions != nil && permissions.CanEdit
		if store.repository == "" {
			canWrite = appWrite
		}
	}
	if writing && !canWrite {
		if !viewer.hasViewer {
			c.Header("WWW-Authenticate", middlewares.HelmRealm)
			helmoci.Error(c.Writer, 401, "UNAUTHORIZED", "login required")
		} else {
			helmoci.Error(c.Writer, 403, "DENIED", "chart edit permission required")
		}
		return
	}

	registry := helmoci.Registry{Store: store, Root: filepath.Join(config.Config.DataPath, "oci-staging"), MaxBytes: int64(settings.MaxUploadMB) * 1024 * 1024, StagingAccess: canWrite, StagingScope: scope}
	registry.ServeHTTP(c.Writer, c.Request)
	if c.Request.Method == "PUT" && op == "manifests" && c.Writer.Status() == http.StatusCreated {
		audit.WriteAudit(c.Request.Context(), db, viewer.auditActor(), "app.helm.push", "pushed OCI Helm chart "+repo)
	}
}

type helmOCIStore struct {
	db               *bun.DB
	appID, name      string
	repository       string
	ownerID, spaceID uuid.UUID
	viewer           *helmViewer
}

func registryChartManager(viewer helmViewer, ownerID, spaceID uuid.UUID) bool {
	if !viewer.hasViewer {
		return false
	}
	if viewer.serviceAccount != nil {
		// Service accounts only act inside their own Space.
		return spaceID != uuid.Nil && spaceID == viewer.serviceAccount.SpaceID
	}
	if viewer.role == "admin" {
		return true
	}
	if spaceID != uuid.Nil {
		_, member := viewer.editorIDs["space:"+spaceID.String()]
		return member
	}
	return ownerID != uuid.Nil && viewer.id == ownerID
}

func (s *helmOCIStore) versions(ctx context.Context) ([]models.HelmChartVersion, error) {
	var chart models.HelmChart
	query := s.db.NewSelect().Model(&chart)
	if s.repository != "" {
		query = query.Where("oci_repository = ?", s.repository)
	} else {
		query = query.Where("app_id = ? AND source = ? AND source_name = ?", s.appID, models.HelmSourceUpload, s.name)
	}
	if err := query.Scan(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, helmoci.ErrNotFound
		}
		return nil, err
	}
	if chart.RegistrySpaceID != uuid.Nil && s.viewer != nil && !registryChartManager(*s.viewer, chart.RegistryOwnerID, chart.RegistrySpaceID) {
		var app *models.Apps
		if chart.AppID != "" {
			var loaded models.Apps
			if err := s.db.NewSelect().Model(&loaded).Where("id = ?", chart.AppID).Scan(ctx); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			} else if err == nil {
				app = &loaded
			}
		}
		if !s.viewer.canReadSpaceChart(chart, app) {
			return nil, helmoci.ErrNotFound
		}
	}
	var versions []models.HelmChartVersion
	if err := s.db.NewSelect().Model(&versions).Where("chart_id = ? AND oci_manifest IS NOT NULL", chart.ID).Scan(ctx); err != nil {
		return nil, err
	}
	return versions, nil
}
func (s *helmOCIStore) Manifest(ctx context.Context, ref string) ([]byte, error) {
	versions, err := s.versions(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range versions {
		if strings.ReplaceAll(v.Version, "+", "_") == ref || helmoci.Digest(v.OCIManifest) == ref {
			return v.OCIManifest, nil
		}
	}
	return nil, helmoci.ErrNotFound
}
func (s *helmOCIStore) Tags(ctx context.Context) ([]string, error) {
	versions, err := s.versions(ctx)
	if errors.Is(err, helmoci.ErrNotFound) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	tags := make([]string, 0, len(versions))
	for _, v := range versions {
		tags = append(tags, strings.ReplaceAll(v.Version, "+", "_"))
	}
	return tags, nil
}
func (s *helmOCIStore) Blob(ctx context.Context, digest string) ([]byte, error) {
	versions, err := s.versions(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range versions {
		if helmoci.Digest(v.OCIConfig) == digest {
			return v.OCIConfig, nil
		}
		if len(v.OCIProvenance) > 0 && helmoci.Digest(v.OCIProvenance) == digest {
			return v.OCIProvenance, nil
		}
		var m helmoci.Manifest
		if err := json.Unmarshal(v.OCIManifest, &m); err != nil {
			return nil, err
		}
		for _, layer := range m.Layers {
			if layer.MediaType == helmoci.ChartType && layer.Digest == digest {
				path, err := helmcharts.PackagePath(config.Config.DataPath, v.StoragePath)
				if err != nil {
					return nil, err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return nil, err
				}
				if helmoci.Digest(data) != digest {
					return nil, errors.New("stored chart digest mismatch")
				}
				return data, nil
			}
		}
	}
	return nil, helmoci.ErrNotFound
}
func (s *helmOCIStore) Publish(ctx context.Context, a helmoci.Artifact) error {
	var err error
	if s.repository != "" {
		_, err = helmcharts.UploadRegistryPackage(ctx, s.db, s.appID, s.ownerID, s.spaceID, s.repository, a.Chart, a.Manifest, a.Config, a.Provenance)
	} else {
		_, err = helmcharts.UploadOCIPackage(ctx, s.db, s.appID, a.Chart, a.Manifest, a.Config, a.Provenance)
	}
	if errors.Is(err, helmcharts.ErrVersionExists) || errors.Is(err, helmcharts.ErrNameTaken) || isUniqueViolation(err) {
		return helmoci.ErrConflict
	}
	return err
}
