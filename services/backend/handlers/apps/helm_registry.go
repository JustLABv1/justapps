package apps

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/httperror"
	"justapps-backend/pkg/audit"
	"justapps-backend/pkg/models"
)

// ListRegistryCharts lists charts the caller owns or manages through a Space.
// Public visibility never grants the right to adopt another user's chart.
func ListRegistryCharts(c *gin.Context, db *bun.DB) {
	viewer, settings, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}
	if !viewer.hasViewer {
		helmChallenge(c)
		return
	}
	var spaces []uuid.UUID
	for key := range viewer.editorIDs {
		if len(key) > 6 && key[:6] == "space:" {
			if id, err := uuid.Parse(key[6:]); err == nil {
				spaces = append(spaces, id)
			}
		}
	}
	charts := make([]models.HelmChart, 0)
	query := db.NewSelect().Model(&charts).Where("oci_repository IS NOT NULL AND app_id IS NULL")
	if viewer.role != "admin" {
		query = query.WhereGroup(" AND ", func(q *bun.SelectQuery) *bun.SelectQuery {
			return q.Where("registry_space_id IS NULL AND registry_owner_id = ?", viewer.id).WhereOr("registry_space_id IN (?)", bun.In(spaces))
		})
	}
	if err := query.OrderExpr("name ASC").Scan(c.Request.Context()); err != nil {
		httperror.InternalServerError(c, "Charts konnten nicht geladen werden", err)
		return
	}
	base, err := url.Parse(helmRepoBaseURL(c, settings))
	if err != nil {
		httperror.InternalServerError(c, "Registry-URL ist ungültig", err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"charts": charts, "pushUrl": "oci://" + base.Host + "/charts", "registryHost": base.Host})
}

func UpdateRegistryChart(c *gin.Context, db *bun.DB) {
	viewer, _, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}
	id, err := uuid.Parse(c.Param("chartId"))
	if err != nil {
		httperror.StatusNotFound(c, "Chart nicht gefunden", err)
		return
	}
	var req struct {
		Public *bool `json:"public"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Public == nil {
		httperror.StatusBadRequest(c, "public muss gesetzt sein", nil)
		return
	}
	err = db.RunInTx(c.Request.Context(), nil, func(ctx context.Context, tx bun.Tx) error {
		var chart models.HelmChart
		if err := tx.NewSelect().Model(&chart).Where("id = ? AND app_id IS NULL", id).For("UPDATE").Scan(ctx); err != nil {
			return err
		}
		if chart.RegistrySpaceID != uuid.Nil || chart.OCIRepository == "" || !registryChartManager(viewer, chart.RegistryOwnerID, chart.RegistrySpaceID) {
			return errors.New("chart cannot be changed")
		}
		_, err := tx.NewUpdate().Model(&chart).Set("registry_public = ?", *req.Public).Set("updated_at = ?", time.Now().UTC()).WherePK().Exec(ctx)
		return err
	})
	if err != nil {
		httperror.StatusConflict(c, "Nur eigene, persönliche Charts ohne App können freigegeben werden", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, viewer.id.String(), "helm.chart.visibility", fmt.Sprintf("changed registry chart %s public=%t", id, *req.Public))
	c.JSON(http.StatusOK, gin.H{"public": *req.Public})
}

func LinkRegistryChart(c *gin.Context, db *bun.DB) {
	app, userID, ok := requireHelmEditorAccess(c, db)
	if !ok {
		return
	}
	var req struct {
		ChartID uuid.UUID `json:"chartId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChartID == uuid.Nil {
		httperror.StatusBadRequest(c, "Chart-ID fehlt", err)
		return
	}
	viewer, _, ok := loadHelmViewer(c, db)
	if !ok {
		return
	}
	if err := linkRegistryChart(c.Request.Context(), db, req.ChartID, app.ID, app.SpaceID, viewer); err != nil {
		httperror.StatusConflict(c, "Chart kann nicht verknüpft werden: Prüfen Sie Besitz, Space-Mitgliedschaft und vorhandene Charts", err)
		return
	}
	audit.WriteAudit(c.Request.Context(), db, userID.String(), "app.helm.link", fmt.Sprintf("linked registry chart %s to app %s", req.ChartID, app.ID))
	respondHelmApp(c, db, app)
}

func linkRegistryChart(ctx context.Context, db *bun.DB, id uuid.UUID, appID string, targetSpace *uuid.UUID, viewer helmViewer) error {
	return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var chart models.HelmChart
		if err := tx.NewSelect().Model(&chart).Where("id = ?", id).Scan(ctx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "helm-upload:"+chart.SourceName); err != nil {
			return err
		}
		if err := tx.NewSelect().Model(&chart).Where("id = ? AND app_id IS NULL", id).For("UPDATE").Scan(ctx); err != nil {
			return err
		}
		if chart.RegistrySpaceID != uuid.Nil && (targetSpace == nil || *targetSpace != chart.RegistrySpaceID) {
			return errors.New("space charts can only be linked inside their Space")
		}
		if chart.OCIRepository == "" || !registryChartManager(viewer, chart.RegistryOwnerID, chart.RegistrySpaceID) {
			return errors.New("not a chart manager")
		}
		exists, err := tx.NewSelect().Model((*models.HelmChart)(nil)).Where("app_id = ? AND source = ? AND source_name = ?", appID, models.HelmSourceUpload, chart.SourceName).Exists(ctx)
		if err != nil {
			return err
		}
		if exists {
			return helmcharts.ErrNameTaken
		}
		_, err = tx.NewUpdate().Model(&chart).Set("app_id = ?", appID).Set("updated_at = ?", time.Now().UTC()).WherePK().Exec(ctx)
		return err
	})
}

func registryChartManageAccess(ctx context.Context, db *bun.DB, chart models.HelmChart, viewerID uuid.UUID, role string, authenticated bool) (bool, error) {
	if chart.OCIRepository == "" {
		return true, nil
	}
	if !authenticated {
		return false, nil
	}
	if role == "admin" {
		return true, nil
	}
	if chart.RegistrySpaceID == uuid.Nil {
		return viewerID == chart.RegistryOwnerID, nil
	}
	return db.NewSelect().Model((*models.PrivateSpace)(nil)).Where("ps.id = ?", chart.RegistrySpaceID).
		Where("ps.owner_id = ? OR EXISTS (SELECT 1 FROM private_space_members sm WHERE sm.space_id = ps.id AND sm.user_id = ? AND sm.accepted)", viewerID, viewerID).Exists(ctx)
}
