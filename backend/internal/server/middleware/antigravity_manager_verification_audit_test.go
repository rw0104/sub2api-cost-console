package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityManagerVerificationAuditBoundaries(t *testing.T) {
	repo := &auditCaptureRepository{}
	audit := service.NewAuditLogService(repo, nil)
	audit.Start()
	router := gin.New()
	router.Use(gin.HandlerFunc(NewAuditLogMiddleware(audit)))
	router.GET("/api/v1/admin/accounts/:id/antigravity/verification", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, action := range []string{"verify", "activate"} {
		router.POST("/api/v1/admin/accounts/:id/antigravity/"+action, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/7/antigravity/"+action, bytes.NewBufferString(`{"unexpected":"synthetic-secret-canary"}`))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(httptest.NewRecorder(), request)
	}
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/7/antigravity/verification", nil))
	audit.Stop()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Len(t, repo.logs, 3)
	for _, entry := range repo.logs {
		require.Contains(t, entry.Action, "admin.accounts.antigravity_verification.")
		require.NotContains(t, entry.RequestBody, "synthetic-secret-canary")
		if entry.Action != "admin.accounts.antigravity_verification.read" {
			require.Equal(t, "<credential-bearing body omitted>", entry.RequestBody)
		}
	}
}
