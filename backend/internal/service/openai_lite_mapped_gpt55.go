package service

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func mappedGPT55RequiresFullResponses(account *Account, body []byte) bool {
	return account != nil && account.IsOpenAIOAuthLike() && strings.TrimSpace(gjson.GetBytes(body, "model").String()) == "gpt-5.5"
}

// Filter the outbound copy before taking the plugin snapshot. Rebuilding the
// body from ingress later would restore the WS-only client session on retries.
func filterMappedGPT55LiteMetadata(account *Account, body []byte) ([]byte, error) {
	if !isOpenAIResponsesLiteWebSocketPayload(body) || !mappedGPT55RequiresFullResponses(account, body) {
		return body, nil
	}
	filtered, err := sjson.DeleteBytes(body, "client_metadata."+responsesLiteWSMetadataKey)
	if err != nil {
		return nil, fmt.Errorf("remove mapped GPT-5.5 Lite metadata: %w", err)
	}
	return filtered, nil
}

// The HTTP bridge can re-add the header after building the request.
func applyMappedGPT55LiteCompatibility(req *http.Request, account *Account, body []byte) {
	if req != nil && isOpenAIResponsesLiteHeader(req.Header.Get(responsesLiteHeader)) && mappedGPT55RequiresFullResponses(account, body) {
		req.Header.Del(responsesLiteHeader)
	}
}
