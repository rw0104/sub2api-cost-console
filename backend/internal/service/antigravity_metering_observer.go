package service

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const antigravityMeteringKey = "sub2api.antigravity.response_metering"

// Each upstream response gets its own observation. A failed candidate must
// never contribute counters or content to the next candidate's settlement.
type antigravityMeteringObservation struct {
	usage        *ClaudeUsage
	counters     antigravityCumulativeUsage
	firstContent time.Time
}

type antigravityCumulativeUsage struct {
	prompt, cached, candidates, thoughts, image int
}

// A provider frame may update just one cumulative field. Validate the entire
// frame before replacing any previous reading. Never add cumulative frames.
func (o *antigravityMeteringObservation) mergeUsage(metadata gjson.Result) {
	if !metadata.IsObject() {
		return
	}
	next := o.counters
	found := false
	read := func(value gjson.Result, dst *int) bool {
		if !value.Exists() {
			return true
		}
		n, err := strconv.ParseUint(value.Raw, 10, 31)
		if value.Type != gjson.Number || err != nil {
			return false
		}
		*dst = int(n)
		found = true
		return true
	}
	if !read(metadata.Get("promptTokenCount"), &next.prompt) ||
		!read(metadata.Get("cachedContentTokenCount"), &next.cached) ||
		!read(metadata.Get("candidatesTokenCount"), &next.candidates) ||
		!read(metadata.Get("thoughtsTokenCount"), &next.thoughts) {
		return
	}
	if details := metadata.Get("candidatesTokensDetails"); details.Exists() {
		if !details.IsArray() {
			return
		}
		imageSeen, valid := false, true
		details.ForEach(func(_, detail gjson.Result) bool {
			if detail.Get("modality").String() == "IMAGE" {
				count := detail.Get("tokenCount")
				valid = !imageSeen && count.Exists() && read(count, &next.image)
				imageSeen = true
			}
			return valid
		})
		if !valid {
			return
		}
	}
	if !found || int64(next.candidates)+int64(next.thoughts) > 1<<31-1 {
		return
	}
	o.counters = next
	o.usage = &ClaudeUsage{
		InputTokens: max(next.prompt-next.cached, 0), CacheReadInputTokens: next.cached,
		OutputTokens: next.candidates + next.thoughts, ImageOutputTokens: next.image,
	}
}

func (o *antigravityMeteringObservation) trustedUsage() ClaudeUsage {
	if o.usage == nil {
		return ClaudeUsage{}
	}
	return *o.usage
}

func beginAntigravityMetering(c *gin.Context) *antigravityMeteringObservation {
	observation := &antigravityMeteringObservation{}
	c.Set(antigravityMeteringKey, observation)
	return observation
}

func observeAntigravityMetering(c *gin.Context, payload string) {
	if c == nil {
		return
	}
	raw, exists := c.Get(antigravityMeteringKey)
	observation, ok := raw.(*antigravityMeteringObservation)
	if !exists || !ok {
		return
	}
	hasUsage := strings.Contains(payload, `"usageMetadata"`)
	if !observation.firstContent.IsZero() && !hasUsage {
		return
	}
	inner := gjson.Get(payload, "response")
	if !inner.IsObject() {
		inner = gjson.Parse(payload)
	}
	if observation.firstContent.IsZero() {
		inner.Get("candidates").ForEach(func(_, candidate gjson.Result) bool {
			candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
				if part.Get("text").String() != "" || part.Get("functionCall.name").String() != "" ||
					part.Get("inlineData.data").String() != "" || part.Get("fileData.fileUri").String() != "" {
					observation.firstContent = time.Now()
					return false
				}
				return true
			})
			return observation.firstContent.IsZero()
		})
	}
	if !hasUsage || !inner.IsObject() || !gjson.Valid(inner.Raw) {
		return
	}
	observation.mergeUsage(inner.Get("usageMetadata"))
}

func (o *antigravityMeteringObservation) state(disconnected bool) AntigravityUsageState {
	if o.usage == nil {
		return AntigravityUsagePending
	}
	if disconnected {
		return AntigravityUsagePartial
	}
	return AntigravityUsageActual
}

// Only a response with delivered content is eligible for partial settlement.
// Keepalive-only responses and attempts that can still fail over yield nil.
func (o *antigravityMeteringObservation) partial(c *gin.Context, resp *http.Response, requested, resolved string, start time.Time, err error) *ForwardResult {
	var failover *UpstreamFailoverError
	if o.firstContent.IsZero() || !c.Writer.Written() || errors.As(err, &failover) {
		return nil
	}
	MarkResponseCommitted(c)
	firstMS := int(o.firstContent.Sub(start).Milliseconds())
	result := &ForwardResult{
		RequestID: resp.Header.Get("x-request-id"), UpstreamHeaders: resp.Header,
		Model: requested, UpstreamModel: resolved, Stream: true,
		UpstreamResponseModel:         observedUpstreamResponseModel(c),
		UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
		Duration:                      time.Since(start), FirstTokenMs: &firstMS,
		AntigravityUsageState: o.state(true),
	}
	if o.usage != nil {
		result.Usage = *o.usage
	}
	return result
}
