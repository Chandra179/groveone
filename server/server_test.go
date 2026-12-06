package server

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type readinessStoreStub struct {
	closed bool
}

func (s readinessStoreStub) IsClosed() bool {
	return s.closed
}

func TestReadinessHandler(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	orderDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = orderDB.Close() }()

	tests := []struct {
		name          string
		store         readinessStoreStub
		inventoryDown bool
		orderDown     bool
		wantStatus    int
		wantBody      string
	}{
		{name: "ready", wantStatus: http.StatusOK, wantBody: `{"status":"ready"}`},
		{name: "badger closed", store: readinessStoreStub{closed: true},
			wantStatus: http.StatusServiceUnavailable, wantBody: `{"status":"not_ready"}`},
		{name: "inventory database down", inventoryDown: true,
			wantStatus: http.StatusServiceUnavailable, wantBody: `{"status":"not_ready"}`},
		{name: "order database down", orderDown: true,
			wantStatus: http.StatusOK,
			wantBody:   `{"status":"degraded","order_database":"unavailable"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			targetInventoryDB := db
			if tt.inventoryDown {
				targetInventoryDB = openClosedDB(t)
			}
			targetOrderDB := orderDB
			if tt.orderDown {
				targetOrderDB = openClosedDB(t)
			}
			gin.SetMode(gin.TestMode)
			response := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(response)
			context.Request = httptest.NewRequest(http.MethodGet, "/ready", nil)

			readinessHandler(targetInventoryDB, targetOrderDB, tt.store)(context)

			require.Equal(t, tt.wantStatus, response.Code)
			require.JSONEq(t, tt.wantBody, response.Body.String())
		})
	}
}

func openClosedDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "closed.db"))
	require.NoError(t, err)
	require.NoError(t, db.Close())
	return db
}

func TestListenAddress(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		port string
		want string
	}{
		{port: "8080", want: ":8080"},
		{port: ":8080", want: ":8080"},
		{port: "127.0.0.1:8080", want: "127.0.0.1:8080"},
	} {
		if got := listenAddress(tt.port); got != tt.want {
			t.Errorf("listenAddress(%q) = %q, want %q", tt.port, got, tt.want)
		}
	}
}
