package platform

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/httperror"
	"justapps-backend/pkg/audit"
	"justapps-backend/pkg/models"

	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"
)

type helmSettingsResponse struct {
	models.HelmSettings
	EnvironmentProxy bool `json:"environmentProxy"`
}

// GetHelmSettings returns the chart hosting configuration.
func GetHelmSettings(c *gin.Context, db *bun.DB) {
	settings, err := helmcharts.LoadSettings(c.Request.Context(), db)
	if err != nil {
		httperror.InternalServerError(c, "Helm-Einstellungen konnten nicht geladen werden", err)
		return
	}
	c.JSON(http.StatusOK, helmResponse(settings))
}

func helmResponse(settings models.HelmSettings) helmSettingsResponse {
	empty := settings
	empty.HTTPProxy, empty.HTTPSProxy = "", ""
	return helmSettingsResponse{HelmSettings: settings, EnvironmentProxy: helmcharts.ProxyConfigured(empty)}
}

// UpdateHelmSettings saves the chart hosting configuration.
func UpdateHelmSettings(c *gin.Context, db *bun.DB) {
	var req models.HelmSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		httperror.StatusBadRequest(c, "Ungültige Helm-Einstellungen", err)
		return
	}
	req.ID = "default"
	req.PublicBaseURL = strings.TrimRight(strings.TrimSpace(req.PublicBaseURL), "/")
	req.HTTPProxy = strings.TrimSpace(req.HTTPProxy)
	req.HTTPSProxy = strings.TrimSpace(req.HTTPSProxy)
	req.NoProxy = strings.TrimSpace(req.NoProxy)
	req.UpdatedAt = time.Now().UTC()

	for label, value := range map[string]string{"Öffentliche URL": req.PublicBaseURL, "HTTP-Proxy": req.HTTPProxy, "HTTPS-Proxy": req.HTTPSProxy} {
		if value == "" {
			continue
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https" && (label == "Öffentliche URL" || parsed.Scheme != "socks5")) {
			httperror.StatusBadRequest(c, fmt.Sprintf("%s ist keine gültige URL", label), errors.New("invalid url"))
			return
		}
	}
	if req.MaxUploadMB < 1 || req.MaxUploadMB > 500 {
		httperror.StatusBadRequest(c, "Die maximale Upload-Größe muss zwischen 1 und 500 MB liegen", errors.New("max upload out of range"))
		return
	}
	if req.UpstreamRefreshMinutes < 0 || req.UpstreamRefreshMinutes > 7*24*60 {
		httperror.StatusBadRequest(c, "Das Abgleich-Intervall muss zwischen 0 (aus) und 10080 Minuten liegen", errors.New("refresh interval out of range"))
		return
	}

	_, err := db.NewInsert().Model(&req).
		On("CONFLICT (id) DO UPDATE").
		Set("enabled = EXCLUDED.enabled").
		Set("public_base_url = EXCLUDED.public_base_url").
		Set("http_proxy = EXCLUDED.http_proxy").
		Set("https_proxy = EXCLUDED.https_proxy").
		Set("no_proxy = EXCLUDED.no_proxy").
		Set("allow_private_networks = EXCLUDED.allow_private_networks").
		Set("max_upload_mb = EXCLUDED.max_upload_mb").
		Set("upstream_refresh_minutes = EXCLUDED.upstream_refresh_minutes").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(c.Request.Context())
	if err != nil {
		httperror.InternalServerError(c, "Helm-Einstellungen konnten nicht gespeichert werden", err)
		return
	}
	if userID, ok := c.Get("user_id"); ok {
		audit.WriteAudit(c.Request.Context(), db, fmt.Sprint(userID), "settings.helm.update", "updated helm chart hosting settings")
	}
	c.JSON(http.StatusOK, helmResponse(req))
}
