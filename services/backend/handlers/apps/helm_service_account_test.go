package apps

import (
	"net/http/httptest"
	"testing"

	"justapps-backend/config"
	"justapps-backend/middlewares"
	"justapps-backend/pkg/models"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

func TestHelmOCIServiceAccount(t *testing.T) {
	space, otherSpace, owner := uuid.New(), uuid.New(), uuid.New()
	old := config.Config
	config.Config = &config.RestfulConf{DataPath: t.TempDir()}
	defer func() { config.Config = old }()

	type chartRow struct {
		space  uuid.UUID
		public bool
	}
	for _, tc := range []struct {
		name   string
		access string
		method string
		repo   string
		chart  *chartRow
		want   int
	}{
		{name: "login", access: models.ServiceAccountPull, method: "GET", repo: "", want: 200},
		{name: "pull own space", access: models.ServiceAccountPull, method: "GET", repo: "spaces/" + space.String() + "/charts/demo", chart: &chartRow{space: space}, want: 200},
		{name: "pull other space", access: models.ServiceAccountPush, method: "GET", repo: "spaces/" + otherSpace.String() + "/charts/demo", chart: &chartRow{space: otherSpace}, want: 404},
		{name: "pull-only cannot push", access: models.ServiceAccountPull, method: "POST", repo: "spaces/" + space.String() + "/charts/demo", chart: &chartRow{space: space}, want: 403},
		{name: "push own space", access: models.ServiceAccountPush, method: "POST", repo: "spaces/" + space.String() + "/charts/demo", chart: &chartRow{space: space}, want: 202},
		{name: "push new chart into own space", access: models.ServiceAccountPush, method: "POST", repo: "spaces/" + space.String() + "/charts/demo", want: 202},
		{name: "personal private chart hidden", access: models.ServiceAccountPush, method: "GET", repo: "charts/demo", chart: &chartRow{}, want: 404},
		{name: "personal public chart readable", access: models.ServiceAccountPull, method: "GET", repo: "charts/demo", chart: &chartRow{public: true}, want: 200},
		{name: "personal public chart not writable", access: models.ServiceAccountPush, method: "POST", repo: "charts/demo", chart: &chartRow{public: true}, want: 403},
		{name: "no personal namespace", access: models.ServiceAccountPush, method: "POST", repo: "charts/demo", want: 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			db := bun.NewDB(sqlDB, pgdialect.New())
			defer db.Close()
			mock.ExpectQuery("SELECT .*helm_settings").WillReturnRows(sqlmock.NewRows([]string{"id", "enabled", "max_upload_mb"}).AddRow("default", true, 1))
			path := "/v2/"
			if tc.repo != "" {
				chartID := uuid.New()
				rows := func() *sqlmock.Rows {
					r := sqlmock.NewRows([]string{"id", "app_id", "source", "source_name", "oci_repository", "registry_owner_id", "registry_space_id", "registry_public"})
					if tc.chart != nil {
						var spaceValue any
						if tc.chart.space != uuid.Nil {
							spaceValue = tc.chart.space
						}
						r.AddRow(chartID, nil, "upload", "demo", tc.repo, owner, spaceValue, tc.chart.public)
					}
					return r
				}
				mock.ExpectQuery("SELECT .*app_helm_charts").WillReturnRows(rows())
				if tc.chart == nil && tc.repo != "charts/demo" {
					mock.ExpectQuery("SELECT .*private_spaces").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
				}
				if tc.want == 200 {
					mock.ExpectQuery("SELECT .*app_helm_charts").WillReturnRows(rows())
					mock.ExpectQuery("SELECT .*app_helm_chart_versions").WillReturnRows(sqlmock.NewRows([]string{"id"}))
				}
				path += tc.repo + "/tags/list"
				if tc.method == "POST" {
					path = "/v2/" + tc.repo + "/blobs/uploads/"
				}
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(tc.method, path, nil)
			c.Set(middlewares.HelmServiceAccountKey, models.SpaceServiceAccount{ID: uuid.New(), SpaceID: space, Access: tc.access})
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

func TestServiceAccountViewerVisibility(t *testing.T) {
	space := uuid.New()
	viewer := serviceAccountViewer(models.SpaceServiceAccount{ID: uuid.New(), SpaceID: space, Access: models.ServiceAccountPull})
	ownSpace, foreignSpace := space, uuid.New()
	cases := []struct {
		name string
		app  models.Apps
		want bool
	}{
		{"app in own space", models.Apps{ID: "a", SpaceID: &ownSpace, Status: "published"}, true},
		{"app in other space", models.Apps{ID: "b", SpaceID: &foreignSpace, Status: "published"}, false},
		{"hidden public app", models.Apps{ID: "c", IsHidden: true, Status: "published"}, false},
		{"published public app", models.Apps{ID: "d", Status: "published"}, true},
	}
	for _, tc := range cases {
		if got := viewer.canView(tc.app); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
	if viewer.canPush() {
		t.Error("pull account must not push")
	}
	if got := viewer.auditActor(); got == viewer.id.String() {
		t.Errorf("audit actor must name the service account, got %q", got)
	}
}
