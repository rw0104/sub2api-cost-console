package service

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Only normalize provider counters. Keep content, model declarations and
// unrelated metadata intact, including details for other modalities.
func normalizeAntigravityCollectedUsage(c *gin.Context, response map[string]any) bool {
	raw, _ := c.Get(antigravityMeteringKey)
	obs, ok := raw.(*antigravityMeteringObservation)
	if !ok || response == nil {
		return false
	}
	metadata, _ := response["usageMetadata"].(map[string]any)
	if obs.usage == nil {
		if _, exists := response["usageMetadata"]; exists {
			delete(response, "usageMetadata")
			return true
		}
		return false
	}
	changed := false
	if metadata == nil {
		metadata = make(map[string]any)
		response["usageMetadata"] = metadata
		changed = true
	}
	set := func(key string, n int) {
		value, exists := metadata[key]
		if (exists || n != 0) && value != float64(n) {
			metadata[key] = n
			changed = true
		}
	}
	set("promptTokenCount", obs.counters.prompt)
	set("cachedContentTokenCount", obs.counters.cached)
	set("candidatesTokenCount", obs.counters.candidates)
	set("thoughtsTokenCount", obs.counters.thoughts)
	details, isArray := metadata["candidatesTokensDetails"].([]any)
	if _, exists := metadata["candidatesTokensDetails"]; exists && !isArray {
		delete(metadata, "candidatesTokensDetails")
		changed = true
	}
	imageSeen := false
	kept := details[:0]
	for _, rawDetail := range details {
		detail, _ := rawDetail.(map[string]any)
		if detail["modality"] == "IMAGE" {
			if imageSeen {
				changed = true
				continue
			}
			imageSeen = true
			if detail["tokenCount"] != float64(obs.counters.image) {
				detail["tokenCount"] = obs.counters.image
				changed = true
			}
		}
		kept = append(kept, rawDetail)
	}
	if !imageSeen && obs.counters.image > 0 {
		kept = append(kept, map[string]any{"modality": "IMAGE", "tokenCount": obs.counters.image})
		changed = true
	}
	if isArray || len(kept) > 0 {
		metadata["candidatesTokensDetails"] = kept
	}
	return changed
}

func normalizeAntigravityUsageLine(c *gin.Context, line, payload string) string {
	if !strings.Contains(payload, `"usageMetadata"`) {
		return line
	}
	path := "usageMetadata"
	if gjson.Get(payload, "response").IsObject() {
		path = "response.usageMetadata"
	}
	metadata := gjson.Get(payload, path)
	if !metadata.Exists() {
		return line
	}
	var value any
	if json.Unmarshal([]byte(metadata.Raw), &value) != nil {
		return line
	}
	frame := map[string]any{"usageMetadata": value}
	if !normalizeAntigravityCollectedUsage(c, frame) {
		return line
	}
	var updated string
	var err error
	if normalized, ok := frame["usageMetadata"]; ok {
		updated, err = sjson.Set(payload, path, normalized)
	} else {
		updated, err = sjson.Delete(payload, path)
	}
	if err != nil {
		return line
	}
	return strings.Replace(line, payload, updated, 1)
}
