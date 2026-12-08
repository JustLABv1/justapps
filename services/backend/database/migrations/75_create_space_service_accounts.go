package migrations

import (
	"context"

	"github.com/uptrace/bun"
)

// Service accounts belong to a Space, not to a person, so CI pipelines and
// deployment tools keep working when people leave. Only a SHA-256 hash of the
// token is stored.
func init() {
	Migrations.MustRegister(func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS space_service_accounts (
   id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
   space_id UUID NOT NULL REFERENCES private_spaces(id) ON DELETE CASCADE,
   name TEXT NOT NULL,
   access TEXT NOT NULL CHECK (access IN ('pull', 'push')),
   token_hash TEXT NOT NULL,
   token_prefix TEXT NOT NULL,
   disabled BOOLEAN NOT NULL DEFAULT false,
   expires_at TIMESTAMPTZ,
   created_by UUID REFERENCES users(id) ON DELETE SET NULL,
   created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
   updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
   rotated_at TIMESTAMPTZ,
   last_used_at TIMESTAMPTZ
 );
 CREATE UNIQUE INDEX IF NOT EXISTS space_service_accounts_token_hash_idx ON space_service_accounts (token_hash);
 CREATE UNIQUE INDEX IF NOT EXISTS space_service_accounts_name_idx ON space_service_accounts (space_id, lower(name))`)
		return err
	}, func(ctx context.Context, db *bun.DB) error {
		_, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS space_service_accounts`)
		return err
	})
}
