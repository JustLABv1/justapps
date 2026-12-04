package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// Helm chart sources.
const (
	HelmSourceUpload   = "upload"
	HelmSourceGit      = "git"
	HelmSourceUpstream = "upstream"
)

// HelmChart is one chart an app publishes through the JustApps Helm
// repository. Name is unique across the instance because the global
// index.yaml has a single namespace of chart names. SourceName is the name in
// the chart's own Chart.yaml; it differs from Name when an alias is set.
type HelmChart struct {
	bun.BaseModel `bun:"table:app_helm_charts,alias:hc"`

	ID                        uuid.UUID `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	AppID                     string    `bun:"app_id,nullzero" json:"appId"`
	RegistryOwnerID           uuid.UUID `bun:"registry_owner_id,type:uuid,nullzero" json:"-"`
	RegistrySpaceID           uuid.UUID `bun:"registry_space_id,type:uuid,nullzero" json:"registrySpaceId,omitempty"`
	RegistryPublic            bool      `bun:"registry_public,notnull,default:false" json:"registryPublic"`
	OCIRepository             string    `bun:"oci_repository,nullzero" json:"ociRepository,omitempty"`
	Name                      string    `bun:"name,notnull" json:"name"`
	SourceName                string    `bun:"source_name,notnull,default:''" json:"sourceName"`
	Source                    string    `bun:"source,notnull" json:"source"`
	GitPath                   string    `bun:"git_path,notnull,default:''" json:"gitPath"`
	UpstreamRef               string    `bun:"upstream_ref,notnull,default:''" json:"upstreamRef"`
	UpstreamChart             string    `bun:"upstream_chart,notnull,default:''" json:"upstreamChart"`
	UpstreamUsername          string    `bun:"upstream_username,notnull,default:''" json:"upstreamUsername"`
	UpstreamPasswordEncrypted string    `bun:"upstream_password_encrypted,notnull,default:''" json:"-"`
	UpstreamPasswordNonce     string    `bun:"upstream_password_nonce,notnull,default:''" json:"-"`
	UpstreamPasswordKeyVer    string    `bun:"upstream_password_key_version,notnull,default:''" json:"-"`
	VersionConstraint         string    `bun:"version_constraint,notnull,default:''" json:"versionConstraint"`
	IncludePrerelease         bool      `bun:"include_prerelease,notnull,default:false" json:"includePrerelease"`
	UseProxy                  bool      `bun:"use_proxy,notnull,default:true" json:"useProxy"`
	LastRefreshStatus         string    `bun:"last_refresh_status,notnull,default:'never'" json:"lastRefreshStatus"`
	LastRefreshError          string    `bun:"last_refresh_error,notnull,default:''" json:"lastRefreshError"`
	LastRefreshWarnings       []string  `bun:"last_refresh_warnings,type:jsonb,notnull,default:'[]'" json:"lastRefreshWarnings"`
	LastRefreshedAt           time.Time `bun:"last_refreshed_at,nullzero" json:"lastRefreshedAt"`
	CreatedAt                 time.Time `bun:"created_at,notnull,default:current_timestamp" json:"createdAt"`
	UpdatedAt                 time.Time `bun:"updated_at,notnull,default:current_timestamp" json:"updatedAt"`
}

// HelmChartVersion is one published version of a HelmChart. StoragePath is
// empty for an upstream version that nobody has pulled yet; UpstreamURL then
// says where to fetch it from.
type HelmChartVersion struct {
	bun.BaseModel `bun:"table:app_helm_chart_versions,alias:hcv"`

	ID            uuid.UUID      `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	ChartID       uuid.UUID      `bun:"chart_id,type:uuid,notnull" json:"chartId"`
	Version       string         `bun:"version,notnull" json:"version"`
	AppVersion    string         `bun:"app_version,notnull,default:''" json:"appVersion"`
	Description   string         `bun:"description,notnull,default:''" json:"description"`
	Digest        string         `bun:"digest,notnull,default:''" json:"digest"`
	SizeBytes     int64          `bun:"size_bytes,notnull,default:0" json:"sizeBytes"`
	StoragePath   string         `bun:"storage_path,notnull,default:''" json:"-"`
	UpstreamURL   string         `bun:"upstream_url,notnull,default:''" json:"-"`
	OCIManifest   []byte         `bun:"oci_manifest,type:bytea" json:"-"`
	OCIConfig     []byte         `bun:"oci_config,type:bytea" json:"-"`
	OCIProvenance []byte         `bun:"oci_provenance,type:bytea" json:"-"`
	Metadata      map[string]any `bun:"metadata,type:jsonb,notnull,default:'{}'" json:"metadata"`
	Warnings      []string       `bun:"warnings,type:jsonb,notnull,default:'[]'" json:"warnings"`
	CreatedAt     time.Time      `bun:"created_at,notnull,default:current_timestamp" json:"createdAt"`
	UpdatedAt     time.Time      `bun:"updated_at,notnull,default:current_timestamp" json:"updatedAt"`
}

// HelmSettings is the singleton platform configuration for chart hosting.
type HelmSettings struct {
	bun.BaseModel `bun:"table:helm_settings,alias:hs"`

	ID                     string    `bun:"id,pk" json:"-"`
	Enabled                bool      `bun:"enabled,notnull,default:true" json:"enabled"`
	PublicBaseURL          string    `bun:"public_base_url,notnull,default:''" json:"publicBaseUrl"`
	HTTPProxy              string    `bun:"http_proxy,notnull,default:''" json:"httpProxy"`
	HTTPSProxy             string    `bun:"https_proxy,notnull,default:''" json:"httpsProxy"`
	NoProxy                string    `bun:"no_proxy,notnull,default:''" json:"noProxy"`
	AllowPrivateNetworks   bool      `bun:"allow_private_networks,notnull,default:false" json:"allowPrivateNetworks"`
	MaxUploadMB            int       `bun:"max_upload_mb,notnull,default:10" json:"maxUploadMb"`
	UpstreamRefreshMinutes int       `bun:"upstream_refresh_minutes,notnull,default:360" json:"upstreamRefreshMinutes"`
	UpdatedAt              time.Time `bun:"updated_at,notnull,default:current_timestamp" json:"updatedAt"`
}

// HelmChartResponse is a chart with its versions as the management API and
// the app detail page show it.
type HelmChartResponse struct {
	CanManage bool `json:"canManage"`
	HelmChart
	PasswordConfigured bool                      `json:"passwordConfigured"`
	Versions           []HelmChartVersionSummary `json:"versions"`
}

type HelmChartVersionSummary struct {
	OCI         bool      `json:"oci"`
	Version     string    `json:"version"`
	AppVersion  string    `json:"appVersion"`
	Description string    `json:"description"`
	Digest      string    `json:"digest"`
	SizeBytes   int64     `json:"sizeBytes"`
	Cached      bool      `json:"cached"`
	Warnings    []string  `json:"warnings"`
	CreatedAt   time.Time `json:"createdAt"`
}

type HelmAppResponse struct {
	Enabled      bool                `json:"enabled"`
	RepoURL      string              `json:"repoUrl"`
	OCIRepoURL   string              `json:"ociRepoUrl"`
	AppRepoURL   string              `json:"appRepoUrl"`
	RequiresAuth bool                `json:"requiresAuth"`
	CanManage    bool                `json:"canManage"`
	GitLinked    bool                `json:"gitLinked"`
	Charts       []HelmChartResponse `json:"charts"`
}
