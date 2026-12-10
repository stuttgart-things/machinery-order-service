package api

import (
	"slices"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/usage"
)

// SeesPlatform reports whether the caller gets the platform-facing usage
// parts (#81): with auth off, admins, and the PlatformRoles
// (USAGE_PLATFORM_ROLES). This is presentation, not access control: the
// Order resource holds every part, so usage texts never hold secrets.
func (s *Server) SeesPlatform(c *Caller) bool {
	if s.IsAdmin(c) {
		return true
	}
	for _, r := range c.ID.Roles {
		if slices.Contains(s.PlatformRoles, r) {
			return true
		}
	}
	return false
}

// ForCaller is body as caller c sees it: an order without the platform
// parts unless SeesPlatform. Other bodies pass unchanged.
func (s *Server) ForCaller(c *Caller, body any) any {
	if o, ok := body.(*v1alpha1.Order); ok && o != nil {
		return ForAudience(o, s.SeesPlatform(c))
	}
	return body
}

// ForAudience is o without its platform-facing usage (the platform parts of
// status.usage, the rendered spec.platformUsage) unless platform. It copies
// o only when it drops something.
func ForAudience(o *v1alpha1.Order, platform bool) *v1alpha1.Order {
	if platform || o == nil || !hasPlatform(o) {
		return o
	}
	o = o.DeepCopy()
	if u := o.Status.Usage; u != nil {
		u.Parts = slices.DeleteFunc(u.Parts, func(p v1alpha1.UsagePart) bool { return usage.Platform(p.Audience) })
	}
	for _, rd := range []*v1alpha1.Rendered{o.Spec.Rendered, o.Status.Rendered} {
		if rd != nil {
			rd.PlatformUsage = ""
		}
	}
	return o
}

func hasPlatform(o *v1alpha1.Order) bool {
	if u := o.Status.Usage; u != nil && slices.ContainsFunc(u.Parts, func(p v1alpha1.UsagePart) bool { return usage.Platform(p.Audience) }) {
		return true
	}
	for _, rd := range []*v1alpha1.Rendered{o.Spec.Rendered, o.Status.Rendered} {
		if rd != nil && rd.PlatformUsage != "" {
			return true
		}
	}
	return false
}
