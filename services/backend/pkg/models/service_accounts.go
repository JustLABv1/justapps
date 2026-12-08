package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// Service account access levels.
const (
	ServiceAccountPull = "pull"
	ServiceAccountPush = "push"
)

// SpaceServiceAccount is a non-personal identity of a Space for machines such
// as CI pipelines and deployment tools. It can only use the Helm repository
// and the OCI registry, and only sees what members of its Space see.
type SpaceServiceAccount struct {
	bun.BaseModel `bun:"table:space_service_accounts,alias:ssa"`

	ID          uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	SpaceID     uuid.UUID  `bun:"space_id,type:uuid,notnull" json:"spaceId"`
	Name        string     `bun:"name,notnull" json:"name"`
	Access      string     `bun:"access,notnull" json:"access"`
	TokenHash   string     `bun:"token_hash,notnull" json:"-"`
	TokenPrefix string     `bun:"token_prefix,notnull" json:"tokenPrefix"`
	Disabled    bool       `bun:"disabled,notnull,default:false" json:"disabled"`
	ExpiresAt   *time.Time `bun:"expires_at" json:"expiresAt"`
	CreatedBy   uuid.UUID  `bun:"created_by,type:uuid,nullzero" json:"createdBy,omitempty"`
	CreatedAt   time.Time  `bun:"created_at,notnull,default:current_timestamp" json:"createdAt"`
	UpdatedAt   time.Time  `bun:"updated_at,notnull,default:current_timestamp" json:"updatedAt"`
	RotatedAt   *time.Time `bun:"rotated_at" json:"rotatedAt"`
	LastUsedAt  *time.Time `bun:"last_used_at" json:"lastUsedAt"`
}

// CanPush reports whether the account may publish charts.
func (a SpaceServiceAccount) CanPush() bool {
	return a.Access == ServiceAccountPush
}
