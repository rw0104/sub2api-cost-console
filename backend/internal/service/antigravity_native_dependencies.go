package service

// AntigravityNativeDependencies scopes outbound clients to one application.
// Zero values select the same built-in clients as a normal server startup.
type AntigravityNativeDependencies struct {
	VerificationClientFactory AntigravityManagerVerificationClientFactory
	HTTPUpstream              HTTPUpstream
}

func ProvideAntigravityLifecycle(admin AdminService, deps AntigravityNativeDependencies) (AntigravityManagerAccountLifecycle, error) {
	return NewAntigravityManagerLifecycleService(admin, deps.VerificationClientFactory)
}

func ProvideAntigravityGatewayService(
	accountRepo AccountRepository,
	cache GatewayCache,
	schedulerSnapshot *SchedulerSnapshotService,
	tokenProvider *AntigravityTokenProvider,
	rateLimitService *RateLimitService,
	upstream HTTPUpstream,
	settings *SettingService,
	internal500Cache Internal500CounterCache,
	deps AntigravityNativeDependencies,
) *AntigravityGatewayService {
	if deps.HTTPUpstream != nil {
		upstream = deps.HTTPUpstream
	}
	return NewAntigravityGatewayService(accountRepo, cache, schedulerSnapshot, tokenProvider,
		rateLimitService, upstream, settings, internal500Cache)
}
