package api

func (o *IdentityOptions) managedSecurityAvailable() bool {
	if !liveIdentityReady(o) || !o.ready.Load() {
		return false
	}
	starter, ok := o.Service.(securityStarter)
	return ok && !nilLiveDependency(starter)
}
