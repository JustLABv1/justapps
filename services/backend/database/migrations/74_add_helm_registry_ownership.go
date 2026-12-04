package migrations

import (
	"context"
	"github.com/uptrace/bun"
)

// Keep registry ownership separate from OCI payload storage: databases may
// already have applied migration 73 before independent charts were added.
func init() {
	Migrations.MustRegister(func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `ALTER TABLE app_helm_charts ALTER COLUMN app_id DROP NOT NULL;
 ALTER TABLE app_helm_charts ADD COLUMN IF NOT EXISTS registry_owner_id UUID REFERENCES users(id) ON DELETE SET NULL,
 ADD COLUMN IF NOT EXISTS registry_space_id UUID REFERENCES private_spaces(id) ON DELETE CASCADE,
 ADD COLUMN IF NOT EXISTS registry_public BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS oci_repository TEXT;
 CREATE UNIQUE INDEX IF NOT EXISTS app_helm_charts_oci_repository_idx ON app_helm_charts (oci_repository) WHERE oci_repository IS NOT NULL;

 CREATE OR REPLACE FUNCTION detach_registry_charts_on_app_delete() RETURNS trigger AS $$
 BEGIN
   UPDATE app_helm_charts SET app_id = NULL, registry_public = false, updated_at = now()
   WHERE app_id = OLD.id AND oci_repository IS NOT NULL;
   RETURN OLD;
 END;
 $$ LANGUAGE plpgsql;
 DROP TRIGGER IF EXISTS detach_registry_charts_before_app_delete ON apps;
 CREATE TRIGGER detach_registry_charts_before_app_delete BEFORE DELETE ON apps
 FOR EACH ROW EXECUTE FUNCTION detach_registry_charts_on_app_delete()`)
		return err
	}, func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `DROP TRIGGER IF EXISTS detach_registry_charts_before_app_delete ON apps;
 DROP FUNCTION IF EXISTS detach_registry_charts_on_app_delete();
 ALTER TABLE app_helm_charts ALTER COLUMN app_id SET NOT NULL;
 DROP INDEX IF EXISTS app_helm_charts_oci_repository_idx;
 ALTER TABLE app_helm_charts DROP COLUMN IF EXISTS registry_owner_id, DROP COLUMN IF EXISTS registry_space_id, DROP COLUMN IF EXISTS registry_public, DROP COLUMN IF EXISTS oci_repository;
`)
		return err
	})
}
