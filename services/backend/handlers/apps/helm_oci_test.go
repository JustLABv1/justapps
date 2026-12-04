package apps

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"justapps-backend/config"
)

func TestHelmOCIPermissions(t *testing.T) {
	userID := uuid.New()
	otherID := uuid.New()
	old := config.Config
	config.Config = &config.RestfulConf{DataPath: t.TempDir()}
	defer func() { config.Config = old }()
	for _, tc := range []struct {
		name, method, path                   string
		authenticated, owner, hidden, locked bool
		want                                 int
	}{
		{name: "login requires token", method: "GET", path: "/v2/", want: 401},
		{name: "authenticated login", method: "GET", path: "/v2/", authenticated: true, want: 200},
		{name: "anonymous push", method: "POST", path: "/v2/apps/test/demo/blobs/uploads/", want: 401},
		{name: "viewer cannot push", method: "POST", path: "/v2/apps/test/demo/blobs/uploads/", authenticated: true, want: 403},
		{name: "owner can push", method: "POST", path: "/v2/apps/test/demo/blobs/uploads/", authenticated: true, owner: true, want: 202},
		{name: "locked app denies owner push", method: "POST", path: "/v2/apps/test/demo/blobs/uploads/", authenticated: true, owner: true, locked: true, want: 403},
		{name: "anonymous hidden pull", method: "GET", path: "/v2/apps/test/demo/tags/list", hidden: true, want: 401},
		{name: "public tags", method: "GET", path: "/v2/apps/test/demo/tags/list", want: 200},
		{name: "public upload session status is private", method: "GET", path: "/v2/apps/test/demo/blobs/uploads/" + uuid.NewString(), want: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			db := bun.NewDB(sqlDB, pgdialect.New())
			defer db.Close()
			mock.ExpectQuery("SELECT .*helm_settings").WillReturnRows(sqlmock.NewRows([]string{"id", "enabled", "max_upload_mb"}).AddRow("default", true, 1))
			if tc.path != "/v2/" {
				if tc.authenticated {
					mock.ExpectQuery("SELECT .*app_editors").WillReturnRows(sqlmock.NewRows([]string{"app_id"}))
					mock.ExpectQuery("SELECT .*private_spaces").WillReturnRows(sqlmock.NewRows([]string{"id"}))
				} else {
					mock.ExpectQuery("SELECT .*platform_settings").WillReturnRows(sqlmock.NewRows([]string{"id", "require_auth_for_app_store"}).AddRow("default", false))
				}
				owner := otherID
				if tc.owner {
					owner = userID
				}
				mock.ExpectQuery("SELECT .*apps").WillReturnRows(sqlmock.NewRows([]string{"id", "owner_id", "is_hidden", "is_locked", "status"}).AddRow("test", owner, tc.hidden, tc.locked, "published"))
				if tc.want == 200 {
					mock.ExpectQuery("SELECT .*app_helm_charts").WillReturnRows(sqlmock.NewRows([]string{"id"}))
				}
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(tc.method, tc.path, nil)
			if tc.authenticated {
				c.Set("user_id", userID)
				c.Set("role", "user")
			}
			ServeHelmOCI(c, db)
			c.Writer.WriteHeaderNow()
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body)
			}
			if tc.want == 401 && !strings.Contains(w.Header().Get("WWW-Authenticate"), "Basic") {
				t.Fatal("missing auth challenge")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnassignedRegistryVisibility(t *testing.T) {
	owner := uuid.New()
	space := uuid.New()
	old := config.Config
	config.Config = &config.RestfulConf{DataPath: t.TempDir()}
	defer func() { config.Config = old }()
	for _, tc := range []struct {
		name                       string
		user                       uuid.UUID
		public, spaceChart, member bool
		method                     string
		want                       int
	}{
		{name: "private anonymous", method: "GET", want: 401},
		{name: "public anonymous", method: "GET", public: true, want: 200},
		{name: "private other user", method: "GET", user: uuid.New(), want: 404},
		{name: "private owner", method: "GET", user: owner, want: 200},
		{name: "public reader cannot push", method: "POST", public: true, user: uuid.New(), want: 403},
		{name: "owner can push", method: "POST", user: owner, want: 202},
		{name: "space anonymous even with public flag", method: "GET", public: true, spaceChart: true, want: 401},
		{name: "space member", method: "GET", user: uuid.New(), member: true, spaceChart: true, want: 200},
		{name: "space nonmember", method: "GET", user: uuid.New(), spaceChart: true, want: 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			db := bun.NewDB(sqlDB, pgdialect.New())
			defer db.Close()
			mock.ExpectQuery("SELECT .*helm_settings").WillReturnRows(sqlmock.NewRows([]string{"id", "enabled", "max_upload_mb"}).AddRow("default", true, 1))
			if tc.user != uuid.Nil {
				mock.ExpectQuery("SELECT .*app_editors").WillReturnRows(sqlmock.NewRows([]string{"app_id"}))
				rows := sqlmock.NewRows([]string{"id"})
				if tc.member {
					rows.AddRow(space)
				}
				mock.ExpectQuery("SELECT .*private_spaces").WillReturnRows(rows)
			} else {
				mock.ExpectQuery("SELECT .*platform_settings").WillReturnRows(sqlmock.NewRows([]string{"id", "require_auth_for_app_store"}).AddRow("default", false))
			}
			repo := "charts/demo"
			var spaceValue any = nil
			if tc.spaceChart {
				repo = "spaces/" + space.String() + "/charts/demo"
				spaceValue = space
			}
			chartID := uuid.New()
			chartRows := func() *sqlmock.Rows {
				return sqlmock.NewRows([]string{"id", "app_id", "source", "source_name", "oci_repository", "registry_owner_id", "registry_space_id", "registry_public"}).AddRow(chartID, nil, "upload", "demo", repo, owner, spaceValue, tc.public)
			}
			mock.ExpectQuery("SELECT .*app_helm_charts").WillReturnRows(chartRows())
			if tc.want == 200 {
				mock.ExpectQuery("SELECT .*app_helm_charts").WillReturnRows(chartRows())
				mock.ExpectQuery("SELECT .*app_helm_chart_versions").WillReturnRows(sqlmock.NewRows([]string{"id"}))
			}
			path := "/v2/" + repo + "/tags/list"
			if tc.method == "POST" {
				path = "/v2/" + repo + "/blobs/uploads/"
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(tc.method, path, nil)
			if tc.user != uuid.Nil {
				c.Set("user_id", tc.user)
				c.Set("role", "user")
			}
			ServeHelmOCI(c, db)
			c.Writer.WriteHeaderNow()
			if w.Code != tc.want {
				t.Fatalf("status %d want %d: %s", w.Code, tc.want, w.Body)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
