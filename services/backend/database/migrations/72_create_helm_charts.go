package migrations

import (
	"context"

	"github.com/uptrace/bun"
)

func init() {
	Migrations.MustRegister(func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS app_helm_charts (
   id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
   app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
   name TEXT NOT NULL,
   source_name TEXT NOT NULL DEFAULT '',
   source TEXT NOT NULL CHECK (source IN ('upload', 'git', 'upstream')),
   git_path TEXT NOT NULL DEFAULT '',
   upstream_ref TEXT NOT NULL DEFAULT '',
   upstream_chart TEXT NOT NULL DEFAULT '',
   upstream_username TEXT NOT NULL DEFAULT '',
   upstream_password_encrypted TEXT NOT NULL DEFAULT '',
   upstream_password_nonce TEXT NOT NULL DEFAULT '',
   upstream_password_key_version TEXT NOT NULL DEFAULT '',
   version_constraint TEXT NOT NULL DEFAULT '',
   include_prerelease BOOLEAN NOT NULL DEFAULT false,
   use_proxy BOOLEAN NOT NULL DEFAULT true,
   last_refresh_status TEXT NOT NULL DEFAULT 'never',
   last_refresh_error TEXT NOT NULL DEFAULT '',
   last_refresh_warnings JSONB NOT NULL DEFAULT '[]',
   last_refreshed_at TIMESTAMPTZ,
   created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
   updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
  );
  CREATE UNIQUE INDEX IF NOT EXISTS app_helm_charts_name_idx ON app_helm_charts (lower(name));
  CREATE INDEX IF NOT EXISTS app_helm_charts_app_idx ON app_helm_charts (app_id);

  CREATE TABLE IF NOT EXISTS app_helm_chart_versions (
   id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
   chart_id UUID NOT NULL REFERENCES app_helm_charts(id) ON DELETE CASCADE,
   version TEXT NOT NULL,
   app_version TEXT NOT NULL DEFAULT '',
   description TEXT NOT NULL DEFAULT '',
   digest TEXT NOT NULL DEFAULT '',
   size_bytes BIGINT NOT NULL DEFAULT 0,
   storage_path TEXT NOT NULL DEFAULT '',
   upstream_url TEXT NOT NULL DEFAULT '',
   metadata JSONB NOT NULL DEFAULT '{}',
   warnings JSONB NOT NULL DEFAULT '[]',
   created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
   updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
   UNIQUE (chart_id, version)
  );

  CREATE TABLE IF NOT EXISTS helm_settings (
   id TEXT PRIMARY KEY,
   enabled BOOLEAN NOT NULL DEFAULT true,
   public_base_url TEXT NOT NULL DEFAULT '',
   http_proxy TEXT NOT NULL DEFAULT '',
   https_proxy TEXT NOT NULL DEFAULT '',
   no_proxy TEXT NOT NULL DEFAULT '',
   allow_private_networks BOOLEAN NOT NULL DEFAULT false,
   max_upload_mb INTEGER NOT NULL DEFAULT 10,
   upstream_refresh_minutes INTEGER NOT NULL DEFAULT 360,
   updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
  );`)
		return err
	}, func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS app_helm_chart_versions;
  DROP TABLE IF EXISTS app_helm_charts;
  DROP TABLE IF EXISTS helm_settings;`)
		return err
	})
}
