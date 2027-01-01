package runtime

// ensurePlatformBindings used to seed platform-specific submission and Hint
// mappings whenever an API or SDK profile was selected. Those mappings
// now belong to the declarative platform profile and are validated and saved by
// platform_profile_set. This entry point only schedules missing-profile
// onboarding.
func (r *Engine) ensurePlatformBindings(server string) error {
	return r.enqueueProfileSetup(server)
}
