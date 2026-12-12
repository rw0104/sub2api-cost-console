package admin

import (
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type antigravityManagerReplacementRequest struct {
	BatchID           string    `json:"batch_id"`
	Data              string    `json:"data"`
	Index             *int      `json:"index"`
	TargetAccountID   int64     `json:"target_account_id"`
	ExpectedUpdatedAt time.Time `json:"expected_updated_at"`
	OperationID       string    `json:"operation_id"`
}

func (h *AccountHandler) ReplaceAntigravityManagerCredentials(c *gin.Context) {
	if _, ok := h.antigravityManagerImporter(c); !ok {
		return
	}
	replacer, ok := h.antigravityLifecycle.(service.AntigravityManagerCredentialReplacer)
	if !ok {
		response.Error(c, http.StatusServiceUnavailable, "Antigravity replacement is unavailable")
		return
	}
	var req antigravityManagerReplacementRequest
	if !decodeAntigravityManagerImportRequest(c, &req) {
		return
	}
	if req.Index == nil || *req.Index < 0 || *req.Index >= service.AntigravityManagerImportMaxAccounts ||
		req.TargetAccountID <= 0 || req.ExpectedUpdatedAt.IsZero() || req.BatchID == "" || req.OperationID == "" {
		response.ErrorWithDetails(c, http.StatusBadRequest, "Invalid replacement request", "ANTIGRAVITY_IMPORT_INVALID_REPLACEMENT", nil)
		return
	}
	result, err := replacer.ReplaceAntigravityManagerCredentials(c.Request.Context(), adminActorScope(c),
		service.AntigravityManagerReplacementInput{
			BatchID: req.BatchID, Data: []byte(req.Data), Index: *req.Index, TargetAccountID: req.TargetAccountID,
			ExpectedUpdatedAt: req.ExpectedUpdatedAt, OperationID: req.OperationID,
		})
	// An acknowledgement can be lost after commit. Invalidate from the durable
	// account in either case so an uncertain outcome cannot keep an old token.
	h.invalidateAntigravityManagerLifecycleToken(c.Request.Context(), req.TargetAccountID)
	if err != nil {
		writeAntigravityManagerImportError(c, err)
		return
	}
	response.Success(c, result)
}
