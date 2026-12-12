package middleware

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityManagerImportBodiesNeverEnterAudit(t *testing.T) {
	repository := &auditCaptureRepository{}
	audit := service.NewAuditLogService(repository, nil)
	audit.Start()
	router := gin.New()
	router.Use(gin.HandlerFunc(NewAuditLogMiddleware(audit)))
	for _, action := range []string{"preview", "confirm", "replace"} {
		path := "/api/v1/admin/accounts/import/antigravity-manager/" + action
		router.POST(path, func(c *gin.Context) {
			body, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			require.Contains(t, string(body), "synthetic-refresh-canary", "auditing must preserve handler input")
			c.Status(http.StatusNoContent)
		})
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"data":"[{\"email\":\"safe@example.invalid\",\"refresh_token\":\"synthetic-refresh-canary\"}]"}`))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusNoContent, recorder.Code)
	}
	audit.Stop()
	repository.mu.Lock()
	defer repository.mu.Unlock()
	require.Len(t, repository.logs, 3)
	var actions []string
	for _, entry := range repository.logs {
		require.Equal(t, "<credential-bearing body omitted>", entry.RequestBody)
		require.NotContains(t, entry.RequestBody, "synthetic-refresh-canary")
		actions = append(actions, entry.Action)
	}
	require.ElementsMatch(t, []string{"admin.accounts.antigravity_import.preview", "admin.accounts.antigravity_import.confirm", "admin.accounts.antigravity_import.replace"}, actions)
}
