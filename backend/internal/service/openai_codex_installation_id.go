package service

import (
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"
)

const openAICodexInstallationIDHeader = "x-codex-installation-id"

// Codex 0.177.3 attaches this sensitive header only to authenticated, trusted
// Responses requests. Check after account scoping and header overrides. A true
// result tells HTTP callers to prevent redirects from copying the identifier.
func filterCodexInstallationID(headers http.Header, targetURL string) bool {
	id := getHeaderRaw(headers, openAICodexInstallationIDHeader)
	deleteHeaderAllForms(headers, openAICodexInstallationIDHeader)
	if strings.TrimSpace(id) == "" || !httpguts.ValidHeaderFieldValue(id) {
		return false
	}
	auth := strings.TrimSpace(headers.Get("Authorization"))
	if auth == "" || strings.EqualFold(auth, "Bearer") || !isTrustedCodexResponsesEndpoint(targetURL) {
		return false
	}
	headers.Set(openAICodexInstallationIDHeader, id)
	return true
}

func isTrustedCodexResponsesEndpoint(targetURL string) bool {
	endpoint, err := url.Parse(targetURL)
	if err != nil || strings.Contains(targetURL, "#") {
		return false
	}
	if endpoint.Scheme == "wss" {
		endpoint.Scheme = "https"
	}
	apiResponses := endpoint.Path == "/v1/responses" && isStrictOfficialOpenAIURL(endpoint, "api.openai.com")
	codexResponses := endpoint.Path == "/backend-api/codex/responses" && isStrictOfficialOpenAIURL(endpoint, "chatgpt.com")
	return apiResponses || codexResponses
}
