package helmcharts

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"justapps-backend/pkg/models"
)

func TestBackgroundRefreshSurvivesRequestCancellation(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	db := bun.NewDB(sqlDB, pgdialect.New())
	defer db.Close()
	mock.ExpectExec("UPDATE .*helm_charts.*last_refresh_status.*refreshing").WillReturnResult(sqlmock.NewResult(0, 1))
	// The source lookup deliberately outlasts the HTTP request. Its failure must
	// still be persisted by the detached worker.
	mock.ExpectQuery("SELECT .*gitlab_app_links").WillDelayFor(50 * time.Millisecond).WillReturnError(sql.ErrNoRows)
	mock.ExpectExec("UPDATE .*helm_charts.*last_refresh_status.*error").WillReturnResult(sqlmock.NewResult(0, 1))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	chart := models.HelmChart{ID: uuid.New(), AppID: "test", Source: models.HelmSourceGit}
	if err := StartChartRefresh(ctx, db, chart); err != nil {
		t.Fatal(err)
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for {
		err = mock.ExpectationsWereMet()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSaveStatusAfterRefreshTimeout(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	db := bun.NewDB(sqlDB, pgdialect.New())
	defer db.Close()
	mock.ExpectExec("UPDATE .*helm_charts.*last_refresh_status.*error").WillReturnResult(sqlmock.NewResult(0, 1))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	chart := models.HelmChart{ID: uuid.New()}
	saveStatus(ctx, db, &chart, nil, context.DeadlineExceeded)
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if chart.LastRefreshError != context.DeadlineExceeded.Error() {
		t.Fatal(chart.LastRefreshError)
	}
}

func TestChartRefreshLeaseExpires(t *testing.T) {
	chart := models.HelmChart{LastRefreshStatus: StatusRefreshing, UpdatedAt: time.Now()}
	if !ChartRefreshRunning(chart) {
		t.Fatal("fresh refresh should be running")
	}
	chart.UpdatedAt = time.Now().Add(-6 * time.Minute)
	if ChartRefreshRunning(chart) {
		t.Fatal("abandoned refresh should be retryable")
	}
}
