package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityManagerImportRoutesUseNativeAccountHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{Account: &adminhandler.AccountHandler{}}}
	registerAccountRoutes(router.Group("/api/v1/admin"), handlers, nil)
	for _, path := range []string{
		"/api/v1/admin/accounts/import/antigravity-manager/preview",
		"/api/v1/admin/accounts/import/antigravity-manager/confirm",
		"/api/v1/admin/accounts/import/antigravity-manager/replace",
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, nil))
		require.Equal(t, http.StatusForbidden, recorder.Code, "registered native handler must enforce its administrator boundary")
		require.Contains(t, recorder.Body.String(), "authenticated administrator")
	}
	registered := make(map[string]bool)
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	require.True(t, registered["POST /api/v1/admin/accounts/data"], "original Sub2API import must remain registered")
	require.True(t, registered["POST /api/v1/admin/accounts/import/codex-session"], "existing native imports must remain registered")
}
