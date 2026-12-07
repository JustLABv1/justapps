package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestLoadConfigWithoutFileUsesEnvAndDefaults(t *testing.T) {
	t.Setenv("BACKEND_REPOSITORY_PROVIDER_ENCRYPTION_SECRET", "enc-secret")
	t.Setenv("BACKEND_JWT_SECRET", "jwt-secret")
	t.Setenv("BACKEND_DATABASE_SERVER", "postgres")
	t.Setenv("BACKEND_DATABASE_PORT", "5433")
	t.Setenv("BACKEND_CORS_ALLOWED_ORIGINS", "https://a.example,https://b.example")

	cm := &ConfigurationManager{viper: viper.New()}
	if err := cm.LoadConfig(""); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	cfg := cm.GetConfig()
	if cfg.RepositoryProviderEncryption.Secret != "enc-secret" || cfg.JWT.Secret != "jwt-secret" {
		t.Errorf("secrets not read from env: %+v", cfg)
	}
	if cfg.Database.Server != "postgres" || cfg.Database.Port != 5433 {
		t.Errorf("database not read from env: %+v", cfg.Database)
	}
	if cfg.Database.Driver != "postgres" || cfg.Port != 8080 || cfg.DataPath != "/app/data" || cfg.LogLevel != "info" {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	if len(cfg.CORS.AllowedOrigins) != 2 {
		t.Errorf("cors origins = %v, want 2 entries", cfg.CORS.AllowedOrigins)
	}
}

func TestLoadConfigWithoutFileRequiresEncryptionSecret(t *testing.T) {
	t.Setenv("BACKEND_REPOSITORY_PROVIDER_ENCRYPTION_SECRET", "")
	cm := &ConfigurationManager{viper: viper.New()}
	if err := cm.LoadConfig(""); err == nil {
		t.Fatal("expected error without encryption secret")
	}
}

func TestLoadConfigEnvOverridesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("port: 9000\nrepository_provider_encryption:\n  secret: from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKEND_PORT", "8181")

	cm := &ConfigurationManager{viper: viper.New()}
	if err := cm.LoadConfig(path); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg := cm.GetConfig()
	if cfg.Port != 8181 || cfg.RepositoryProviderEncryption.Secret != "from-file" {
		t.Errorf("got port=%d secret=%q", cfg.Port, cfg.RepositoryProviderEncryption.Secret)
	}
}
