package middlewares

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"justapps-backend/functions/serviceaccounts"
	"justapps-backend/pkg/models"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

func TestHelmAuthServiceAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token, _, _, err := serviceaccounts.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	accountID, spaceID := uuid.New(), uuid.New()
	past := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		header   string
		rows     func() *sqlmock.Rows
		want     int
		expected bool
	}{
		{name: "basic auth", header: "Basic " + base64.StdEncoding.EncodeToString([]byte("ci:"+token)), want: 200, expected: true,
			rows: func() *sqlmock.Rows {
				return sqlmock.NewRows([]string{"id", "space_id", "access", "disabled", "last_used_at"}).AddRow(accountID, spaceID, "push", false, time.Now())
			}},
		{name: "bearer", header: "Bearer " + token, want: 200, expected: true,
			rows: func() *sqlmock.Rows {
				return sqlmock.NewRows([]string{"id", "space_id", "access", "disabled", "last_used_at"}).AddRow(accountID, spaceID, "pull", false, time.Now())
			}},
		{name: "unknown token", header: "Bearer " + token, want: 401,
			rows: func() *sqlmock.Rows { return sqlmock.NewRows([]string{"id"}) }},
		{name: "disabled", header: "Bearer " + token, want: 401,
			rows: func() *sqlmock.Rows {
				return sqlmock.NewRows([]string{"id", "space_id", "access", "disabled"}).AddRow(accountID, spaceID, "push", true)
			}},
		{name: "expired", header: "Bearer " + token, want: 401,
			rows: func() *sqlmock.Rows {
				return sqlmock.NewRows([]string{"id", "space_id", "access", "disabled", "expires_at"}).AddRow(accountID, spaceID, "push", false, past)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			db := bun.NewDB(sqlDB, pgdialect.New())
			defer db.Close()
			mock.ExpectQuery("SELECT .*space_service_accounts").WillReturnRows(tc.rows())

			router := gin.New()
			router.GET("/", HelmAuth(db), func(c *gin.Context) {
				value, exists := c.Get(HelmServiceAccountKey)
				account, _ := value.(models.SpaceServiceAccount)
				if !exists || account.ID != accountID {
					t.Error("service account missing from context")
				}
				if _, hasUser := c.Get("user_id"); hasUser {
					t.Error("service accounts must not get a user_id")
				}
				c.Status(http.StatusOK)
			})
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.Header.Set("Authorization", tc.header)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, request)
			if w.Code != tc.want {
				t.Fatalf("status %d want %d: %s", w.Code, tc.want, w.Body)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
