package apps

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"github.com/uptrace/bun/migrate"
	"justapps-backend/config"
	"justapps-backend/database/migrations"
	"justapps-backend/functions/helmcharts"
	"justapps-backend/functions/helmoci"
	"justapps-backend/pkg/models"
)

// Run against a disposable Postgres with JUSTAPPS_TEST_POSTGRES_DSN set. Each
// invocation creates and drops only its own randomly named schema.
func TestHelmOCIPersistence(t *testing.T) {
	dsn := os.Getenv("JUSTAPPS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set JUSTAPPS_TEST_POSTGRES_DSN for PostgreSQL integration test")
	}
	ctx := context.Background()
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	sqlDB.SetMaxOpenConns(1)
	db := bun.NewDB(sqlDB, pgdialect.New())
	defer db.Close()
	schema := "oci_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA ?", bun.Ident(schema)); err != nil {
		t.Fatal(err)
	}
	defer db.ExecContext(ctx, "DROP SCHEMA ? CASCADE", bun.Ident(schema))
	if _, err := db.ExecContext(ctx, "SET search_path TO ?", bun.Ident(schema)); err != nil {
		t.Fatal(err)
	}

	if _, err := db.ExecContext(ctx, `CREATE TABLE users (id UUID PRIMARY KEY); CREATE TABLE private_spaces (id UUID PRIMARY KEY); CREATE TABLE apps (id TEXT PRIMARY KEY); INSERT INTO apps(id) VALUES ('one'),('two')`); err != nil {
		t.Fatal(err)
	}

	// Reproduce an upgrade where 73 was already recorded as applied before
	// registry ownership existed. It must not depend on re-running 73.
	selected := migrate.NewMigrations()
	var ownership migrate.Migration
	for _, migration := range migrations.Migrations.Sorted() {
		if migration.Name == "72" || migration.Name == "73" {
			selected.Add(migration)
		}
		if migration.Name == "74" {
			ownership = migration
		}
	}
	if len(selected.Sorted()) != 2 || ownership.Name != "74" {
		t.Fatal("missing Helm migrations")
	}
	migrator := migrate.NewMigrator(db, selected)
	if err := migrator.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exists, err := db.NewSelect().TableExpr("information_schema.columns").Where("table_schema = ? AND table_name = 'app_helm_charts' AND column_name = 'registry_owner_id'", schema).Exists(ctx)
	if err != nil || exists {
		t.Fatalf("73 unexpectedly contains ownership fields: %v", err)
	}
	selected.Add(ownership)
	if group, err := migrator.Migrate(ctx); err != nil || group.ID == 0 {
		t.Fatalf("74 did not migrate the existing schema: %v", err)
	}
	if group, err := migrator.Migrate(ctx); err != nil || group.ID != 0 {
		t.Fatalf("completed upgrade should be a no-op: %v", err)
	}

	old := config.Config
	config.Config = &config.RestfulConf{DataPath: t.TempDir()}
	defer func() { config.Config = old }()
	artifact := func(values string) helmoci.Artifact {
		t.Helper()
		chart, err := helmcharts.PackageFiles("demo", map[string][]byte{"Chart.yaml": []byte("apiVersion: v2\nname: demo\nversion: 1.0.0\n"), "values.yaml": []byte(values)})
		if err != nil {
			t.Fatal(err)
		}
		config := []byte(`{"name":"demo","version":"1.0.0"}`)
		prov := []byte("test provenance bytes")
		m := helmoci.Manifest{SchemaVersion: 2, MediaType: helmoci.ManifestType, Config: helmoci.Descriptor{MediaType: helmoci.ConfigType, Digest: helmoci.Digest(config), Size: int64(len(config))}, Layers: []helmoci.Descriptor{{MediaType: helmoci.ChartType, Digest: helmoci.Digest(chart), Size: int64(len(chart))}, {MediaType: helmoci.ProvenanceType, Digest: helmoci.Digest(prov), Size: int64(len(prov))}}}
		raw, _ := json.Marshal(m)
		blobs := map[string][]byte{helmoci.Digest(chart): chart, helmoci.Digest(config): config, helmoci.Digest(prov): prov}
		a, err := helmoci.Validate("apps/one/demo", "1.0.0", raw, func(d string) ([]byte, error) {
			b, ok := blobs[d]
			if !ok {
				return nil, helmoci.ErrNotFound
			}
			return b, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := artifact("replicas: 1\n")
	first := &helmOCIStore{db: db, appID: "one", name: "demo"}
	if err := first.Publish(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := first.Publish(ctx, a); err != nil {
		t.Fatalf("identical retry failed: %v", err)
	}
	second := &helmOCIStore{db: db, appID: "two", name: "demo"}
	if err := second.Publish(ctx, a); err != nil {
		t.Fatalf("same chart name in another app: %v", err)
	}
	// A new store instance (and no staging files) must serve committed bytes.
	restarted := &helmOCIStore{db: db, appID: "one", name: "demo"}
	raw, err := restarted.Manifest(ctx, helmoci.Digest(a.Manifest))
	if err != nil || !bytes.Equal(raw, a.Manifest) {
		t.Fatalf("manifest after restart: %v", err)
	}
	for _, b := range [][]byte{a.Chart, a.Config, a.Provenance} {
		got, err := restarted.Blob(ctx, helmoci.Digest(b))
		if err != nil || !bytes.Equal(got, b) {
			t.Fatalf("blob after restart: %v", err)
		}
	}
	charts, err := helmcharts.LoadAppCharts(ctx, db, "two")
	if err != nil {
		t.Fatal(err)
	}
	if len(charts) != 1 || charts[0].Chart.Name != "two-demo" || len(charts[0].Versions) != 1 {
		t.Fatalf("classic index alias missing: %+v", charts)
	}
	// Reject a changed package without damaging the existing package or manifest.
	if err := first.Publish(ctx, artifact("replicas: 2\n")); !errors.Is(err, helmoci.ErrConflict) {
		t.Fatalf("changed version accepted: %v", err)
	}
	got, err := first.Blob(ctx, helmoci.Digest(a.Chart))
	if err != nil || !bytes.Equal(got, a.Chart) {
		t.Fatal("immutable chart was changed")
	}
	versions, err := first.versions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := helmcharts.DeleteVersion(ctx, db, versions[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Manifest(ctx, "1.0.0"); !errors.Is(err, helmoci.ErrNotFound) {
		t.Fatalf("deleted version still served: %v", err)
	}
	if _, err := second.Manifest(ctx, "1.0.0"); err != nil {
		t.Fatal("deleting one app's version affected another app")
	}
	owner := uuid.New()
	if _, err := db.ExecContext(ctx, "INSERT INTO users (id) VALUES (?)", owner); err != nil {
		t.Fatal(err)
	}
	manager := helmViewer{id: owner, role: "user", hasViewer: true, editorIDs: map[string]struct{}{}}
	pending := &helmOCIStore{db: db, name: "demo", repository: "charts/demo", ownerID: owner}
	if err := pending.Publish(ctx, a); err != nil {
		t.Fatalf("publish before app exists: %v", err)
	}
	var unlinked models.HelmChart
	if err := db.NewSelect().Model(&unlinked).Where("oci_repository = ?", "charts/demo").Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if unlinked.AppID != "" || unlinked.RegistryPublic || unlinked.RegistryOwnerID != owner {
		t.Fatalf("unsafe unlinked defaults: %+v", unlinked)
	}
	intruder := &helmOCIStore{db: db, name: "demo", repository: "charts/demo", ownerID: uuid.New()}
	if err := intruder.Publish(ctx, a); !errors.Is(err, helmoci.ErrConflict) {
		t.Fatalf("another user claimed chart: %v", err)
	}
	if err := linkRegistryChart(ctx, db, unlinked.ID, "three", nil, helmViewer{id: uuid.New(), role: "user", hasViewer: true}); err == nil {
		t.Fatal("another user linked the chart")
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO apps (id) VALUES ('three')"); err != nil {
		t.Fatal(err)
	}
	if err := linkRegistryChart(ctx, db, unlinked.ID, "three", nil, manager); err != nil {
		t.Fatalf("link later: %v", err)
	}
	if _, err := pending.Manifest(ctx, "1.0.0"); err != nil {
		t.Fatalf("original OCI path changed after linking: %v", err)
	}
	if err := pending.Publish(ctx, a); !errors.Is(err, helmoci.ErrConflict) {
		t.Fatalf("stale pre-link authorization accepted: %v", err)
	}
	pending.appID = "three"
	if err := pending.Publish(ctx, a); err != nil {
		t.Fatalf("push after link: %v", err)
	}
	if err := linkRegistryChart(ctx, db, unlinked.ID, "four", nil, manager); err == nil {
		t.Fatal("chart linked twice")
	}
	spaceID := uuid.New()
	if _, err := db.ExecContext(ctx, "INSERT INTO private_spaces(id) VALUES (?); INSERT INTO apps(id) VALUES ('space-app')", spaceID); err != nil {
		t.Fatal(err)
	}
	scoped := &helmOCIStore{db: db, name: "demo", repository: "spaces/" + spaceID.String() + "/charts/demo", ownerID: owner, spaceID: spaceID}
	if err := scoped.Publish(ctx, a); err != nil {
		t.Fatalf("space chart publish: %v", err)
	}
	var spaceChart models.HelmChart
	if err := db.NewSelect().Model(&spaceChart).Where("oci_repository = ?", scoped.repository).Scan(ctx); err != nil {
		t.Fatal(err)
	}
	member := helmViewer{id: uuid.New(), role: "user", hasViewer: true, editorIDs: map[string]struct{}{"space:" + spaceID.String(): {}}}
	if err := linkRegistryChart(ctx, db, spaceChart.ID, "public-app", nil, member); err == nil {
		t.Fatal("Space chart linked outside private Space")
	}
	if err := linkRegistryChart(ctx, db, spaceChart.ID, "space-app", &spaceID, member); err != nil {
		t.Fatalf("link inside Space: %v", err)
	}

	// Deleting an app detaches independently owned charts instead of destroying
	// their OCI repository or package bytes. They revert to private visibility.
	helmcharts.RemoveAppChartFiles(ctx, db, "three")
	if _, err := db.ExecContext(ctx, "DELETE FROM apps WHERE id = 'three'"); err != nil {
		t.Fatal(err)
	}
	if err := db.NewSelect().Model(&unlinked).Where("id = ?", unlinked.ID).Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if unlinked.AppID != "" || unlinked.RegistryPublic {
		t.Fatal("app deletion did not privately detach registry chart")
	}
	if _, err := pending.Blob(ctx, helmoci.Digest(a.Chart)); err != nil {
		t.Fatalf("app deletion destroyed chart: %v", err)
	}

}
