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

func TestAntigravityManagerVerificationNativeRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := &handler.Handlers{Admin: &handler.AdminHandlers{Account: &adminhandler.AccountHandler{}}}
	registerAccountRoutes(router.Group("/api/v1/admin"), h, nil)
	for _, endpoint := range []struct{ method, path string }{
		{"GET", "/api/v1/admin/accounts/7/antigravity/verification"},
		{"POST", "/api/v1/admin/accounts/7/antigravity/verify"},
		{"POST", "/api/v1/admin/accounts/7/antigravity/activate"},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(endpoint.method, endpoint.path, nil))
		require.Equal(t, http.StatusForbidden, recorder.Code)
		require.Contains(t, recorder.Body.String(), "authenticated administrator")
	}
}
