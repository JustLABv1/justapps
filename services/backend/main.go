package main

import (
	"context"
	"justapps-backend/functions/digest"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"justapps-backend/config"
	"justapps-backend/database"
	"justapps-backend/functions/auth"
	"justapps-backend/functions/helmcharts"
	gitlabsync "justapps-backend/functions/integrations/gitlab"
	"justapps-backend/functions/integrations/linkprober"
	"justapps-backend/router"

	"github.com/alecthomas/kingpin/v2"
	log "github.com/sirupsen/logrus"
)

const version string = "2.1.3"

const defaultConfigFile = "/etc/justapps/config.yaml"

var (
	configFile = kingpin.Flag("config", "Optional config file. Settings can also be provided via BACKEND_* environment variables.").
		Short('c').Default(defaultConfigFile).String()
)

func logging(logLevel string) {
	logLevel = strings.ToLower(logLevel)

	switch logLevel {
	case "info":
		log.SetLevel(log.InfoLevel)
	case "warn":
		log.SetLevel(log.WarnLevel)
	case "error":
		log.SetLevel(log.ErrorLevel)
	case "debug":
		log.SetLevel(log.DebugLevel)
	default:
		log.SetLevel(log.InfoLevel)
	}
}

func main() {
	kingpin.Version(version)
	kingpin.HelpFlag.Short('h')
	kingpin.Parse()

	log.Info("Starting JustApps API. Version: ", version)

	// The config file is optional: without it, settings come from BACKEND_*
	// environment variables and built-in defaults. A custom path passed via
	// --config must exist; the default path may be missing even when passed
	// explicitly (older images and Helm commands still pass it).
	path := *configFile
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if path != defaultConfigFile {
			log.Fatal("Config file not found: ", path)
			return
		}
		log.Info("No config file at ", path, ", using environment variables and defaults")
		path = ""
	} else {
		log.Info("Loading Config File: ", path)
	}

	err := config.GetInstance().LoadConfig(path)
	if err != nil {
		log.Fatal("Failed to load config file", err)
		return
	}

	cfg := config.Config
	log.Info("Config loaded successfully")

	logging(cfg.LogLevel)

	if err := auth.InitOIDC(); err != nil {
		log.Warn("OIDC initialization failed: ", err)
	}

	db := database.StartDatabase(cfg.Database.Driver, cfg.Database.Server, cfg.Database.Port, cfg.Database.User, cfg.Database.Password, cfg.Database.Name)
	if db == nil {
		log.Fatal("Failed to connect to the database")
	}

	backgroundCtx, backgroundCancel := context.WithCancel(context.Background())
	defer backgroundCancel()
	gitlabsync.RegisterPostSyncHook(helmcharts.SyncGitCharts)
	gitlabsync.StartScheduler(backgroundCtx, db, cfg)
	helmcharts.StartScheduler(backgroundCtx, db)
	linkprober.StartScheduler(backgroundCtx, db)
	digest.StartScheduler(backgroundCtx, db, cfg)

	// Set up signal handling for graceful shutdown
	server := router.StartRouter(db, cfg.Port, cfg)

	// Wait for interrupt signal to gracefully shutdown the server
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Info("Shutting down server...")
	backgroundCancel()

	// The server has 30 seconds to finish the request it is currently handling
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Fatal("Server forced to shutdown:", err)
	}

	log.Info("Server exited")
}
