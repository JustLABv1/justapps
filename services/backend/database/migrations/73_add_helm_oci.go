package migrations

import (
	"context"
	"github.com/uptrace/bun"
)

func init() {
	Migrations.MustRegister(func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `ALTER TABLE app_helm_chart_versions
   ADD COLUMN IF NOT EXISTS oci_manifest BYTEA,
   ADD COLUMN IF NOT EXISTS oci_config BYTEA,
   ADD COLUMN IF NOT EXISTS oci_provenance BYTEA;
 CREATE INDEX IF NOT EXISTS app_helm_charts_oci_source_idx ON app_helm_charts (app_id, source_name) WHERE source = 'upload'`)

		return err
	}, func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `DROP INDEX IF EXISTS app_helm_charts_oci_source_idx;
 ALTER TABLE app_helm_chart_versions
   DROP COLUMN IF EXISTS oci_manifest,
   DROP COLUMN IF EXISTS oci_config,
   DROP COLUMN IF EXISTS oci_provenance`)
		return err
	})
}
