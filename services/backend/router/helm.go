package router

import (
	"justapps-backend/handlers/apps"
	"justapps-backend/handlers/platform"
	"justapps-backend/middlewares"

	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"
)

// RegisterHelm registers the Helm chart repository and its management API.
//
// The repository is a classic Helm HTTP repository:
//
//	helm repo add justapps https://<host>/api/v1/helm
//	helm repo add <app> https://<host>/api/v1/helm/apps/<appId>
func RegisterHelm(v1 *gin.RouterGroup, db *bun.DB) {
	repo := v1.Group("/helm", middlewares.HelmAuth(db))
	{
		repo.GET("/index.yaml", func(c *gin.Context) { apps.ServeHelmIndex(c, db) })
		repo.GET("/apps/:appId/index.yaml", func(c *gin.Context) { apps.ServeAppHelmIndex(c, db) })
		repo.GET("/charts/:name/:file", func(c *gin.Context) { apps.ServeHelmChartPackage(c, db) })
	}

	registryManage := v1.Group("/helm", middlewares.Auth(db))
	registryManage.GET("/registry-charts", func(c *gin.Context) { apps.ListRegistryCharts(c, db) })
	registryManage.PATCH("/registry-charts/:chartId", func(c *gin.Context) { apps.UpdateRegistryChart(c, db) })
	v1.GET("/apps/:id/helm", middlewares.OptionalAuth(db), func(c *gin.Context) { apps.GetAppHelm(c, db) })
	manage := v1.Group("/apps/:id/helm", middlewares.Auth(db))
	{
		manage.POST("/link", func(c *gin.Context) { apps.LinkRegistryChart(c, db) })
		manage.POST("/upload", func(c *gin.Context) { apps.UploadAppHelmChart(c, db) })
		manage.POST("/charts", func(c *gin.Context) { apps.CreateAppHelmChart(c, db) })
		manage.PUT("/charts/:chartId", func(c *gin.Context) { apps.UpdateAppHelmChart(c, db) })
		manage.DELETE("/charts/:chartId", func(c *gin.Context) { apps.DeleteAppHelmChart(c, db) })
		manage.POST("/charts/:chartId/refresh", func(c *gin.Context) { apps.RefreshAppHelmChart(c, db) })
		manage.DELETE("/charts/:chartId/versions/:version", func(c *gin.Context) { apps.DeleteAppHelmChartVersion(c, db) })
	}

	settings := v1.Group("/settings/helm", middlewares.Admin(db))
	{
		settings.GET("", func(c *gin.Context) { platform.GetHelmSettings(c, db) })
		settings.PUT("", func(c *gin.Context) { platform.UpdateHelmSettings(c, db) })
	}
}

// RegisterHelmOCI must live at /v2/: OCI clients discover this fixed root.
func RegisterHelmOCI(router *gin.Engine, db *bun.DB) {
	group := router.Group("/v2", middlewares.HelmAuth(db))
	group.Any("", func(c *gin.Context) { apps.ServeHelmOCI(c, db) })
	group.Any("/*path", func(c *gin.Context) { apps.ServeHelmOCI(c, db) })
}
