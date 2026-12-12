package antigravity

import "encoding/json"

// The wire format can omit remainingFraction, or send null. An explicitly
// reported zero is exhausted quota. Missing data carries no such information.
func (q *ModelQuotaInfo) UnmarshalJSON(data []byte) error {
	type plain ModelQuotaInfo
	var decoded struct {
		plain
		Fraction *float64 `json:"remainingFraction"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*q = ModelQuotaInfo(decoded.plain)
	q.RemainingUnknown = decoded.Fraction == nil || *decoded.Fraction < 0 || *decoded.Fraction > 1
	if !q.RemainingUnknown {
		q.RemainingFraction = *decoded.Fraction
	}
	return nil
}

func (q *QuotaSummaryBucket) UnmarshalJSON(data []byte) error {
	type plain QuotaSummaryBucket
	var decoded struct {
		plain
		Fraction *float64 `json:"remainingFraction"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*q = QuotaSummaryBucket(decoded.plain)
	q.RemainingUnknown = decoded.Fraction == nil || *decoded.Fraction < 0 || *decoded.Fraction > 1
	if !q.RemainingUnknown {
		q.RemainingFraction = *decoded.Fraction
	}
	return nil
}
