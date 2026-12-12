package service

import (
	"context"
	"errors"
)

// Protocol fixtures explicitly model a pre-existing, unmanaged account. They
// still exercise the production eligibility boundary before using their cache.
type antigravityManagerLegacyEligibilityFixture struct{ AccountRepository }

func (*antigravityManagerLegacyEligibilityFixture) CheckAntigravityManagerEligibility(context.Context, int64) (bool, bool, error) {
	return false, true, nil
}

// Candidate-pager tests cover the legacy refresh policy. Their Antigravity
// fixture has no manager lifecycle row and must explicitly report that fact.
func (*tokenRefreshCandidateRepo) BeginAntigravityManagerRefresh(context.Context, *Account) (bool, string, error) {
	return false, "", nil
}

func (*tokenRefreshCandidateRepo) PersistAntigravityManagerRefresh(context.Context, *Account, map[string]any, string) (bool, bool, *Account, error) {
	return false, false, nil, errors.New("unexpected trusted persistence on legacy candidate fixture")
}

func (*tokenRefreshCandidateRepo) ReleaseAntigravityManagerRefresh(context.Context, int64, string) error {
	return errors.New("unexpected trusted release on legacy candidate fixture")
}
