package router

import (
	"context"
	"justapps-backend/config"
	"justapps-backend/functions/helmoci"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"

	log "github.com/sirupsen/logrus"
)

func StartRouter(db *bun.DB, port int, config *config.RestfulConf) *http.Server {
	gin.SetMode(gin.ReleaseMode)
	router := gin.Default()

	corsConfig := cors.DefaultConfig()
	if len(config.CORS.AllowedOrigins) > 0 {
		corsConfig.AllowOrigins = config.CORS.AllowedOrigins
	} else {
		// Credentialed requests cannot use the wildcard origin. Keep local
		// development working while requiring deployments with a separate
		// frontend origin to configure BACKEND_CORS_ALLOWED_ORIGINS explicitly.
		corsConfig.AllowOrigins = []string{"http://localhost:3000", "http://127.0.0.1:3000"}
	}
	corsConfig.AllowMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "OPTIONS", "DELETE"}
	corsConfig.AllowHeaders = []string{"Origin", "Authorization", "X-Requested-With", "Content-Type", "Mcp-Protocol-Version", "Mcp-Session-Id", "Mcp-Method", "Mcp-Name"}
	corsConfig.ExposeHeaders = []string{"Content-Length", "Mcp-Session-Id"}
	corsConfig.AllowCredentials = true
	corsConfig.MaxAge = 12 * time.Hour

	router.Use(cors.New(corsConfig))
	Metrics(router, db)
	RegisterHelmOCI(router, db)

	v1 := router.Group("/api/v1")
	{
		Auth(v1, db)
		Token(v1, db)
		User(v1, db)
		Health(v1, db)
		Admin(v1, db)
		RegisterBackups(v1, db, config.DataPath)
		RegisterAI(v1, db)
		RegisterApps(v1, db)
		RegisterFAQ(v1, db)
		RegisterSettings(v1, db)
		RegisterUploads(v1, db, config.DataPath)
		RegisterMCP(v1, db)
		RegisterHelm(v1, db)
	}

	server := &http.Server{
		Addr:    ":" + strconv.Itoa(port),
		Handler: router,
	}

	cleanupCtx, stopCleanup := context.WithCancel(context.Background())
	server.RegisterOnShutdown(stopCleanup)
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			if err := helmoci.CleanupStaging(filepath.Join(config.DataPath, "oci-staging")); err != nil {
				log.WithError(err).Warn("OCI staging cleanup failed")
			}
			select {
			case <-cleanupCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go func() {
		log.Info("Starting Router on port ", strconv.Itoa(port))
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Failed to start server: %v\n", err)
		}
	}()

	return server
}
