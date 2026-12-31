// Package lifetime is the lifetime of an order (#30,
// docs/adr/0008-order-lifetime.md): the ManagementCluster's policy
// (spec.lifetime: default, max, warnBefore, rules), the lifetime an order
// gets at intake and how far it may be extended.
package lifetime

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// DefaultWarnBefore is the warning lead of a policy without warnBefore.
const DefaultWarnBefore = 24 * time.Hour

// Policy is the lifetime policy for one order.
type Policy struct {
	// Default is the lifetime of an order that asks for none; 0 = none.
	Default time.Duration
	// Max is the longest lifetime, from the intake; 0 = no limit.
	Max time.Duration
	// WarnBefore is the warning lead; 0 = no warning.
	WarnBefore time.Duration
	// Rule is the lifetime rule that applied, "" for the cluster's values.
	Rule string
}

// Resolve is the policy of the cluster's lifetime l for an order of
// template with the rendered parameters params by user (with groups): the
// first matching rule over the cluster's values. nil l is the zero Policy
// (no expiry).
func Resolve(l *v1alpha1.Lifetime, user string, groups []string, template string, params map[string]any) Policy {
	if l == nil {
		return Policy{}
	}
	p := Policy{Default: dur(l.Default), Max: dur(l.Max), WarnBefore: DefaultWarnBefore}
	if l.WarnBefore != nil {
		p.WarnBefore = l.WarnBefore.Duration
	}
	for _, r := range l.Rules {
		if !matches(r, user, groups, template, params) {
			continue
		}
		p.Rule = r.Name
		if r.Default != nil {
			p.Default = r.Default.Duration
		}
		if r.Max != nil {
			p.Max = r.Max.Duration
		}
		break
	}
	if p.Max > 0 && p.Default > p.Max {
		p.Default = p.Max
	}
	return p
}

// WarnBefore is the warning lead of the cluster's lifetime l.
func WarnBefore(l *v1alpha1.Lifetime) time.Duration {
	if l == nil || l.WarnBefore == nil {
		return DefaultWarnBefore
	}
	return l.WarnBefore.Duration
}

func matches(r v1alpha1.LifetimeRule, user string, groups []string, template string, params map[string]any) bool {
	if len(r.Templates) > 0 && !slices.Contains(r.Templates, template) {
		return false
	}
	for k, want := range r.Parameters {
		if got, ok := params[k]; !ok || fmt.Sprint(got) != want {
			return false
		}
	}
	if len(r.Users) == 0 && len(r.Groups) == 0 {
		return true
	}
	if user != "" && slices.Contains(r.Users, user) {
		return true
	}
	for _, g := range groups {
		if slices.Contains(r.Groups, g) {
			return true
		}
	}
	return false
}

func dur(d *metav1.Duration) time.Duration {
	if d == nil || d.Duration < 0 {
		return 0
	}
	return d.Duration
}

// ParseDuration reads a lifetime: a Go duration (36h, 90m) or whole days
// and weeks (7d, 2w, 1w3d, 1d12h).
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty")
	}
	var total time.Duration
	rest := s
	for _, unit := range []struct {
		suffix string
		d      time.Duration
	}{{"w", 7 * 24 * time.Hour}, {"d", 24 * time.Hour}} {
		i := strings.Index(rest, unit.suffix)
		if i < 0 {
			continue
		}
		n, err := strconv.Atoi(rest[:i])
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%q is no duration (e.g. 7d, 36h, 2w)", s)
		}
		total += time.Duration(n) * unit.d
		rest = rest[i+1:]
	}
	if rest != "" {
		d, err := time.ParseDuration(rest)
		if err != nil {
			return 0, fmt.Errorf("%q is no duration (e.g. 7d, 36h, 2w)", s)
		}
		total += d
	}
	if total <= 0 {
		return 0, fmt.Errorf("%q: the lifetime must be positive", s)
	}
	return total, nil
}

// Format writes d the way ParseDuration reads it, in days where it can
// (7d, 1d12h, 90m).
func Format(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	day := 24 * time.Hour
	days, rest := d/day, d%day
	r := ""
	if rest > 0 {
		r = rest.String()
		if strings.HasSuffix(r, "m0s") {
			r = strings.TrimSuffix(r, "0s")
		}
		if strings.HasSuffix(r, "h0m") {
			r = strings.TrimSuffix(r, "0m")
		}
	}
	if days == 0 {
		return r
	}
	return fmt.Sprintf("%dd%s", days, r)
}

// Error is a refused lifetime: the message names the limit.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Intake is the lifetime of an order taken now: the requested one ("" =
// the policy's default), checked against the policy's max. nil, nil when
// the order gets none.
func Intake(p Policy, requested string, now time.Time) (*v1alpha1.OrderLifetime, error) {
	d, source := p.Default, "default"
	if requested != "" {
		var err error
		if d, err = ParseDuration(requested); err != nil {
			return nil, &Error{Msg: "lifetime: " + err.Error()}
		}
		source = "orderer"
	}
	if d <= 0 {
		return nil, nil
	}
	if p.Max > 0 && d > p.Max {
		return nil, &Error{Msg: fmt.Sprintf("lifetime: %s is longer than the maximum of %s", Format(d), Format(p.Max))}
	}
	now = now.Truncate(time.Second)
	lt := &v1alpha1.OrderLifetime{
		Requested: metav1.Duration{Duration: d}, Source: source, Rule: p.Rule,
		ExpiresAt: metav1.NewTime(now.Add(d)),
	}
	if p.Max > 0 {
		limit := metav1.NewTime(now.Add(p.Max))
		lt.Limit = &limit
	}
	return lt, nil
}

// Extend is the new expiry of lifetime lt extended now: by requested (a
// duration from now), else until (a time), else by lt.Requested. An
// explicit request past lt.Limit is refused; the default extension stops at
// the limit. A result not later than the current expiry is refused.
func Extend(lt *v1alpha1.OrderLifetime, requested string, until *time.Time, now time.Time) (time.Time, error) {
	if lt == nil {
		return time.Time{}, &Error{Msg: "the order has no lifetime to extend"}
	}
	now = now.Truncate(time.Second)
	explicit := true
	var to time.Time
	switch {
	case requested != "" && until != nil:
		return time.Time{}, &Error{Msg: "lifetime and until: give one of them"}
	case requested != "":
		d, err := ParseDuration(requested)
		if err != nil {
			return time.Time{}, &Error{Msg: "lifetime: " + err.Error()}
		}
		to = now.Add(d)
	case until != nil:
		to = until.Truncate(time.Second)
	default:
		explicit = false
		to = now.Add(lt.Requested.Duration)
	}
	if lt.Limit != nil && to.After(lt.Limit.Time) {
		if explicit {
			return time.Time{}, &Error{Msg: fmt.Sprintf("lifetime: the order may live until %s at the latest", lt.Limit.UTC().Format(time.RFC3339))}
		}
		to = lt.Limit.Time
	}
	if !to.After(lt.ExpiresAt.Time) {
		if lt.Limit != nil && !lt.ExpiresAt.Before(lt.Limit) {
			return time.Time{}, &Error{Msg: fmt.Sprintf("lifetime: the order is at its limit (%s) already", lt.Limit.UTC().Format(time.RFC3339))}
		}
		return time.Time{}, &Error{Msg: fmt.Sprintf("lifetime: %s is not after the current expiry %s", to.UTC().Format(time.RFC3339), lt.ExpiresAt.UTC().Format(time.RFC3339))}
	}
	return to, nil
}

// Start counts lifetime lt anew from at (docs/adr/0010-wait-for-capacity.md):
// expiresAt is at least at plus the requested lifetime, limit moves by the
// same time the start moves. An extension made before is kept when it
// reaches further. It reports whether lt changed; a start not after the
// current one changes nothing.
func Start(lt *v1alpha1.OrderLifetime, at time.Time) bool {
	at = at.Truncate(time.Second)
	if lt == nil || (lt.StartedAt != nil && !at.After(lt.StartedAt.Time)) {
		return false
	}
	var from time.Time
	switch {
	case lt.StartedAt != nil:
		from = lt.StartedAt.Time
	case len(lt.Extensions) > 0:
		from = lt.Extensions[0].From.Add(-lt.Requested.Duration)
	default:
		from = lt.ExpiresAt.Add(-lt.Requested.Duration)
	}
	started := metav1.NewTime(at)
	lt.StartedAt = &started
	moved := at.Sub(from)
	if moved <= 0 {
		return true
	}
	if e := at.Add(lt.Requested.Duration); e.After(lt.ExpiresAt.Time) {
		lt.ExpiresAt = metav1.NewTime(e)
	}
	if lt.Limit != nil {
		limit := metav1.NewTime(lt.Limit.Add(moved))
		lt.Limit = &limit
	}
	return true
}
