package lifetime_test

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/lifetime"
)

func d(s string) *metav1.Duration {
	v, err := time.ParseDuration(s)
	if err != nil {
		panic(err)
	}
	return &metav1.Duration{Duration: v}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"7d": 7 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "1w3d": 10 * 24 * time.Hour,
		"1d12h": 36 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute,
	} {
		if got, err := lifetime.ParseDuration(in); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "x", "d", "-1d", "0s", "7days", "1.5d"} {
		if _, err := lifetime.ParseDuration(in); err == nil {
			t.Errorf("%q: no error", in)
		}
	}
	for in, want := range map[time.Duration]string{
		7 * 24 * time.Hour: "7d", 36 * time.Hour: "1d12h", 90 * time.Minute: "1h30m", time.Hour: "1h", 30 * time.Second: "30s",
	} {
		if got := lifetime.Format(in); got != want {
			t.Errorf("Format(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestResolve(t *testing.T) {
	l := &v1alpha1.Lifetime{
		Default: d("168h"), Max: d("720h"),
		Rules: []v1alpha1.LifetimeRule{
			{Name: "dev", Groups: []string{"group:default/dev"}, Templates: []string{"vm"}, Default: d("72h")},
			{Name: "short", Templates: []string{"bucket"}, Max: d("24h")},
		},
	}
	if p := lifetime.Resolve(nil, "u", nil, "vm", nil); p != (lifetime.Policy{}) {
		t.Errorf("nil: %+v", p)
	}
	p := lifetime.Resolve(l, "user:default/a", []string{"group:default/dev"}, "vm", nil)
	if p.Rule != "dev" || p.Default != 72*time.Hour || p.Max != 720*time.Hour || p.WarnBefore != lifetime.DefaultWarnBefore {
		t.Errorf("dev: %+v", p)
	}
	if p = lifetime.Resolve(l, "user:default/a", nil, "vm", nil); p.Rule != "" || p.Default != 168*time.Hour {
		t.Errorf("no group: %+v", p)
	}
	// a rule without users and groups matches everybody; default capped by max
	if p = lifetime.Resolve(l, "user:default/a", nil, "bucket", nil); p.Rule != "short" || p.Max != 24*time.Hour || p.Default != 24*time.Hour {
		t.Errorf("bucket: %+v", p)
	}
}

// TestResolveParameters: a rule with parameters covers only the orders that
// have all of them; the next rule takes the others (stuttgart-things#6003).
func TestResolveParameters(t *testing.T) {
	l := &v1alpha1.Lifetime{
		Default: d("168h"), Max: d("720h"),
		Rules: []v1alpha1.LifetimeRule{
			{Name: "sandbox", Templates: []string{"llm-key"}, Parameters: map[string]string{"type": "sandbox", "rotation": "0"}, Default: d("720h"), Max: d("8760h")},
			{Name: "key", Templates: []string{"llm-key"}, Default: d("0s"), Max: d("8760h")},
		},
	}
	for _, tc := range []struct {
		template string
		params   map[string]any
		rule     string
		want     time.Duration
	}{
		{"llm-key", map[string]any{"type": "sandbox", "rotation": float64(0)}, "sandbox", 720 * time.Hour},
		{"llm-key", map[string]any{"type": "sandbox", "rotation": float64(1)}, "key", 0},
		{"llm-key", map[string]any{"type": "app", "rotation": float64(0)}, "key", 0},
		{"llm-key", map[string]any{"type": "sandbox"}, "key", 0},
		{"llm-key", nil, "key", 0},
		{"vm", map[string]any{"type": "sandbox", "rotation": float64(0)}, "", 168 * time.Hour},
	} {
		if p := lifetime.Resolve(l, "user:default/a", nil, tc.template, tc.params); p.Rule != tc.rule || p.Default != tc.want {
			t.Errorf("%s %v: %+v", tc.template, tc.params, p)
		}
	}
}

func TestIntakeAndExtend(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	p := lifetime.Policy{Default: 168 * time.Hour, Max: 720 * time.Hour}
	lt, err := lifetime.Intake(p, "", now)
	if err != nil || lt.Source != "default" || !lt.ExpiresAt.Time.Equal(now.Add(168*time.Hour)) || !lt.Limit.Time.Equal(now.Add(720*time.Hour)) {
		t.Fatalf("default: %+v %v", lt, err)
	}
	if lt, err = lifetime.Intake(p, "2d", now); err != nil || lt.Source != "orderer" || lt.Requested.Duration != 48*time.Hour {
		t.Fatalf("2d: %+v %v", lt, err)
	}
	if _, err = lifetime.Intake(p, "31d", now); err == nil || !strings.Contains(err.Error(), "maximum of 30d") {
		t.Errorf("31d: %v", err)
	}
	if lt, err := lifetime.Intake(lifetime.Policy{}, "", now); lt != nil || err != nil {
		t.Errorf("no policy: %+v %v", lt, err)
	}
	if lt, err := lifetime.Intake(lifetime.Policy{}, "400d", now); err != nil || lt.Limit != nil {
		t.Errorf("no max: %+v %v", lt, err)
	}

	lt, _ = lifetime.Intake(p, "2d", now)
	later := now.Add(24 * time.Hour)
	// default: by Requested from now
	if to, err := lifetime.Extend(lt, "", nil, later); err != nil || !to.Equal(later.Add(48*time.Hour)) {
		t.Errorf("default extend: %v %v", to, err)
	}
	if to, err := lifetime.Extend(lt, "7d", nil, later); err != nil || !to.Equal(later.Add(168*time.Hour)) {
		t.Errorf("7d: %v %v", to, err)
	}
	if _, err := lifetime.Extend(lt, "40d", nil, later); err == nil || !strings.Contains(err.Error(), "at the latest") {
		t.Errorf("past limit: %v", err)
	}
	if _, err := lifetime.Extend(lt, "1h", nil, later); err == nil || !strings.Contains(err.Error(), "not after") {
		t.Errorf("shorter: %v", err)
	}
	u := now.Add(10 * 24 * time.Hour)
	if to, err := lifetime.Extend(lt, "", &u, later); err != nil || !to.Equal(u) {
		t.Errorf("until: %v %v", to, err)
	}
	// near the limit the default extension stops there, then refuses
	near := lt.Limit.Add(-time.Hour)
	lt.ExpiresAt = metav1.NewTime(near.Add(-time.Hour))
	if to, err := lifetime.Extend(lt, "", nil, near); err != nil || !to.Equal(lt.Limit.Time) {
		t.Errorf("capped: %v %v", to, err)
	}
	lt.ExpiresAt = *lt.Limit
	if _, err := lifetime.Extend(lt, "", nil, near); err == nil || !strings.Contains(err.Error(), "at its limit") {
		t.Errorf("at limit: %v", err)
	}
	if _, err := lifetime.Extend(nil, "", nil, near); err == nil {
		t.Error("nil lifetime extended")
	}
}

func TestStart(t *testing.T) {
	intake := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(h int) metav1.Time { return metav1.NewTime(intake.Add(time.Duration(h) * time.Hour)) }
	limit := at(48)
	lt := &v1alpha1.OrderLifetime{Requested: metav1.Duration{Duration: 24 * time.Hour}, ExpiresAt: at(24), Limit: &limit}
	if !lifetime.Start(lt, at(10).Time) || !lt.ExpiresAt.Equal(ptr(at(34))) || !lt.Limit.Equal(ptr(at(58))) {
		t.Fatalf("after the wait: %+v", lt)
	}
	if lifetime.Start(lt, at(10).Time) || lifetime.Start(lt, at(9).Time) {
		t.Error("the same or an earlier start changed it")
	}
	// extended while it was built: the further end stays
	lt.Extensions = []v1alpha1.LifetimeExtension{{From: at(34), To: at(50)}}
	lt.ExpiresAt = at(50)
	if !lifetime.Start(lt, at(12).Time) || !lt.ExpiresAt.Equal(ptr(at(50))) || !lt.Limit.Equal(ptr(at(60))) {
		t.Errorf("Ready after an extension: %+v", lt)
	}
	if lifetime.Start(nil, intake) {
		t.Error("no lifetime")
	}
}

func ptr(t metav1.Time) *metav1.Time { return &t }
