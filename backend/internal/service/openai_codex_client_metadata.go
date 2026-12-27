package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// This is a per-turn value in response.create, never a handshake header.
// The same spelling inside the turn JSON is ordinary caller metadata.
const codexWSClientSessionKey = "ws_request_header_oai_client_session"

// All Responses HTTP sends, including retries and protocol bridges, must
// snapshot the same bytes that will reach the protection transport.
func (s *OpenAIGatewayService) newResponsesHTTPPost(ctx context.Context, account *Account, targetURL string, body []byte) (*http.Request, error) {
	body, err := filterCodexWSClientSession(body, "")
	if err != nil {
		return nil, fmt.Errorf("filter HTTP client metadata: %w", err)
	}
	body, err = filterMappedGPT55LiteMetadata(account, body)
	if err != nil {
		return nil, err
	}
	ctx = s.withProtectionOriginal(ctx, account, body)
	return http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
}

func (s *OpenAIGatewayService) syncCodexMetadataOriginator(body map[string]any, account *Account) bool {
	metadata, _ := body["client_metadata"].(map[string]any)
	source, _ := metadata["originator"].(string)
	if strings.TrimSpace(source) == "" || !codexIdentityEnforcement.Load() {
		return false
	}
	effective := resolveCodexOutboundIdentity(s.codexIdentityOverrideUA(account)).originator
	if effective == source {
		return false
	}
	metadata["originator"] = effective
	return true
}

func stripCodexSamplingHeaderFields(headers http.Header) {
	for name, values := range headers {
		if strings.EqualFold(name, openAIWSTurnMetadataHeader) {
			for i, value := range values {
				values[i] = codexTurnMetadataForReplay(value)
			}
		}
	}
}

// Codex 0.180 may attach sampling information only to the body. Reusing that
// information as a header or a default on a later frame would attribute a
// different sampling step to the previous response. Keep opaque legacy values.
func codexTurnMetadataForReplay(raw string) string {
	if !strings.Contains(raw, "sampling_request_id") && !strings.Contains(raw, "predecessor_response_ids") && !strings.Contains(raw, "\\u") {
		return raw
	}
	if !gjson.Valid(raw) || !gjson.Parse(raw).IsObject() {
		return raw
	}
	var err error
	for _, key := range []string{"sampling_request_id", "predecessor_response_ids"} {
		if gjson.Get(raw, key).Exists() {
			raw, err = sjson.Delete(raw, key)
			if err != nil {
				return ""
			}
		}
	}
	return raw
}

func allowCodexWSClientSession(wsURL string, warmup bool, turnMetadata string) bool {
	// The gateway generates Host from the target URL. Account overrides
	// cannot set Host. A bridge or a failed URL resolution supplies no URL.
	if warmup || !strings.HasPrefix(wsURL, "wss://") || !isTrustedCodexResponsesEndpoint(wsURL) {
		return false
	}
	kind := strings.TrimSpace(gjson.Get(turnMetadata, "request_kind").String())
	return kind == "" || kind == openAIWSRequestKindTurn
}

// Filter before taking the protection plugin's original-body snapshot.
// Leave the raw request untouched when the optional field isn't present.
func filterCodexWSClientSession(body []byte, wsURL string) ([]byte, error) {
	if !bytes.Contains(body, []byte(codexWSClientSessionKey)) && !JSONMayEscapePlainASCII(body) {
		return body, nil
	}
	const key = "client_metadata." + codexWSClientSessionKey
	if !gjson.GetBytes(body, key).Exists() {
		return body, nil
	}
	if wsURL != "" && gjson.GetBytes(body, "type").Str == "response.create" &&
		allowCodexWSClientSession(wsURL, gjson.GetBytes(body, "generate").Raw == "false", gjson.GetBytes(body, "client_metadata."+openAIWSTurnMetadataHeader).String()) {
		return body, nil
	}
	return sjson.DeleteBytes(body, key)
}

// Only the metadata object is mutable between an ordinary send, prewarm and
// retry. Its values are strings, including the serialized turn metadata.
func cloneCodexClientMetadata(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return maps.Clone(typed)
	case map[string]string:
		meta := make(map[string]any, len(typed))
		for key, value := range typed {
			meta[key] = value
		}
		return meta
	default:
		return nil
	}
}

func hasCodexTurnMetadata(metadata map[string]any) bool {
	raw, _ := metadata[openAIWSTurnMetadataHeader].(string)
	raw = strings.TrimSpace(raw)
	return strings.HasPrefix(raw, "{") && json.Valid([]byte(raw))
}
