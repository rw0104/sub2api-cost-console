package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// The uploaded document stays a string until the bounded format parser handles
// it, preserving duplicate JSON fields and the exact bytes bound to a batch.
type antigravityManagerPreviewRequest struct {
	Data    string                                  `json:"data"`
	Options service.AntigravityManagerImportOptions `json:"options"`
}

type antigravityManagerConfirmRequest struct {
	BatchID         string                                  `json:"batch_id"`
	Data            string                                  `json:"data"`
	SelectedIndexes []int                                   `json:"selected_indexes"`
	Options         service.AntigravityManagerImportOptions `json:"options"`
}

func (h *AccountHandler) PreviewAntigravityManagerImport(c *gin.Context) {
	importer, ok := h.antigravityManagerImporter(c)
	if !ok {
		return
	}
	var request antigravityManagerPreviewRequest
	if !decodeAntigravityManagerImportRequest(c, &request) {
		return
	}
	preview, err := importer.PreviewAntigravityManagerImport(c.Request.Context(), adminActorScope(c), []byte(request.Data), request.Options)
	if err != nil {
		writeAntigravityManagerImportError(c, err)
		return
	}
	response.Success(c, preview)
}

func (h *AccountHandler) ConfirmAntigravityManagerImport(c *gin.Context) {
	importer, ok := h.antigravityManagerImporter(c)
	if !ok {
		return
	}
	var request antigravityManagerConfirmRequest
	if !decodeAntigravityManagerImportRequest(c, &request) {
		return
	}
	result, err := importer.ConfirmAntigravityManagerImport(c.Request.Context(), adminActorScope(c), service.AntigravityManagerImportConfirmInput{
		BatchID: request.BatchID, Data: []byte(request.Data), SelectedIndexes: request.SelectedIndexes, Options: request.Options,
	})
	if err != nil {
		writeAntigravityManagerImportError(c, err)
		return
	}
	response.Success(c, result)
}

func (h *AccountHandler) antigravityManagerImporter(c *gin.Context) (service.AntigravityManagerImporter, bool) {
	// These routes inherit admin authentication and the scoped-key guard. Keep
	// this explicit boundary as well: migration cannot enumerate or overwrite
	// accounts on behalf of a partially privileged administrator key.
	if adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Forbidden(c, "Antigravity migration requires full administrator access")
		return nil, false
	}
	subject, authenticated := middleware.GetAuthSubjectFromContext(c)
	role, rolePresent := middleware.GetUserRoleFromContext(c)
	if !authenticated || subject.UserID <= 0 || !rolePresent || role != "admin" {
		response.Forbidden(c, "Antigravity migration requires an authenticated administrator")
		return nil, false
	}
	importer, ok := h.adminService.(service.AntigravityManagerImporter)
	if !ok {
		response.Error(c, http.StatusServiceUnavailable, "Antigravity migration is unavailable")
		return nil, false
	}
	return importer, true
}

func decodeAntigravityManagerImportRequest(c *gin.Context, target any) bool {
	// Allow JSON string escaping overhead without accepting an unbounded HTTP
	// body. The embedded document has its own independent 10 MiB limit.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2*service.AntigravityManagerImportMaxBytes)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(target)
	if err == nil {
		var trailing any
		if decoder.Decode(&trailing) == io.EOF {
			return true
		}
	}
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		response.Error(c, http.StatusRequestEntityTooLarge, "Antigravity import request is too large")
	} else {
		response.BadRequest(c, "Invalid Antigravity import request")
	}
	return false
}

func writeAntigravityManagerImportError(c *gin.Context, err error) {
	// Errors may originate from a DB driver or credential parser. Do not pass
	// them through ErrorFrom, which logs internal error text before responding.
	code := infraerrors.Code(err)
	reason := infraerrors.Reason(err)
	if (code >= 400 && code < 500 || code == http.StatusServiceUnavailable) &&
		strings.HasPrefix(reason, "ANTIGRAVITY_IMPORT_") && len(reason) <= 96 {
		response.ErrorWithDetails(c, code, "Antigravity import request could not be completed", reason, nil)
		return
	}
	response.InternalError(c, "Antigravity import could not be completed")
}
