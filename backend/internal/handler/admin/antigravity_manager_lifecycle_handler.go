package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) GetAntigravityManagerVerification(c *gin.Context) {
	api, id, ok := h.antigravityManagerLifecycleRequest(c)
	if !ok {
		return
	}
	view, err := api.GetAntigravityManagerVerification(c.Request.Context(), adminActorScope(c), id)
	if err != nil {
		writeAntigravityManagerLifecycleError(c, err)
		return
	}
	response.Success(c, view)
}

func (h *AccountHandler) VerifyAntigravityManagerAccount(c *gin.Context) {
	api, id, ok := h.antigravityManagerLifecycleRequest(c)
	if !ok {
		return
	}
	var input service.AntigravityManagerVerifyAccountInput
	if !decodeAntigravityManagerLifecycleRequest(c, &input) {
		return
	}
	view, err := api.VerifyAntigravityManagerAccount(c.Request.Context(), adminActorScope(c), id, input)
	// A refresh can have been durably saved even if a later identity/quota step
	// failed or the caller disconnected. Clear only committed account state.
	h.invalidateAntigravityManagerLifecycleToken(c.Request.Context(), id)
	if err != nil {
		writeAntigravityManagerLifecycleError(c, err)
		return
	}
	response.Success(c, view)
}

func (h *AccountHandler) ActivateAntigravityManagerAccount(c *gin.Context) {
	api, id, ok := h.antigravityManagerLifecycleRequest(c)
	if !ok {
		return
	}
	var input service.AntigravityManagerActivateAccountInput
	if !decodeAntigravityManagerLifecycleRequest(c, &input) {
		return
	}
	view, err := api.ActivateAntigravityManagerAccount(c.Request.Context(), adminActorScope(c), id, input)
	if err != nil {
		writeAntigravityManagerLifecycleError(c, err)
		return
	}
	h.invalidateAntigravityManagerLifecycleToken(c.Request.Context(), id)
	response.Success(c, view)
}

func (h *AccountHandler) antigravityManagerLifecycleRequest(c *gin.Context) (service.AntigravityManagerAccountLifecycle, int64, bool) {
	if adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Forbidden(c, "Antigravity verification requires full administrator access")
		return nil, 0, false
	}
	subject, authenticated := middleware.GetAuthSubjectFromContext(c)
	role, rolePresent := middleware.GetUserRoleFromContext(c)
	if !authenticated || subject.UserID <= 0 || !rolePresent || role != "admin" {
		response.Forbidden(c, "Antigravity verification requires an authenticated administrator")
		return nil, 0, false
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return nil, 0, false
	}
	api := h.antigravityLifecycle
	if api == nil {
		api, _ = h.adminService.(service.AntigravityManagerAccountLifecycle)
	}
	if api == nil {
		response.Error(c, http.StatusServiceUnavailable, "Antigravity verification is unavailable")
		return nil, 0, false
	}
	return api, id, true
}

func decodeAntigravityManagerLifecycleRequest(c *gin.Context, target any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err == nil {
		var trailing any
		if decoder.Decode(&trailing) == io.EOF {
			return true
		}
	}
	response.BadRequest(c, "Invalid Antigravity verification request")
	return false
}

func writeAntigravityManagerLifecycleError(c *gin.Context, err error) {
	code, reason := infraerrors.Code(err), infraerrors.Reason(err)
	if code >= 400 && code <= 503 && strings.HasPrefix(reason, "ANTIGRAVITY_") && len(reason) <= 96 {
		response.ErrorWithDetails(c, code, "Antigravity verification could not be completed", reason, nil)
		return
	}
	response.InternalError(c, "Antigravity verification could not be completed")
}

func (h *AccountHandler) invalidateAntigravityManagerLifecycleToken(parent context.Context, id int64) {
	if h.tokenCacheInvalidator == nil || h.adminService == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer cancel()
	if account, err := h.adminService.GetAccount(ctx, id); err == nil && account != nil {
		h.invalidateScopedAccountToken(ctx, account)
	}
}
