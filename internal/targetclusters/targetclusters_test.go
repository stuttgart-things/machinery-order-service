package targetclusters_test

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	v1alpha1 "github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/targetclusters"
)

func cluster(tc *v1alpha1.TargetClusters) *v1alpha1.ManagementCluster {
	mc := &v1alpha1.ManagementCluster{}
	mc.Name = "machinery-labul"
	mc.Spec.TargetClusters = tc
	return mc
}

func TestNamed(t *testing.T) {
	mc := cluster(&v1alpha1.TargetClusters{Parameters: []string{"clusters", "consumers"}})
	got := targetclusters.Named(mc, map[string]any{
		"clusters":  " apps-dev,,oidc-test1,apps-dev",
		"consumers": []any{"x", "", "y"},
		"other":     "z",
	})
	if strings.Join(got["clusters"], "|") != "apps-dev|oidc-test1" || strings.Join(got["consumers"], "|") != "x|y" || len(got) != 2 {
		t.Errorf("Named = %v", got)
	}
	if got := targetclusters.Named(cluster(nil), map[string]any{"clusters": "a", "consumers": "b"}); len(got) != 1 || got["clusters"][0] != "a" {
		t.Errorf("default parameters: %v", got)
	}
	if got := targetclusters.Named(cluster(nil), map[string]any{"clusters": ""}); len(got) != 0 {
		t.Errorf("empty: %v", got)
	}
}

func TestParamsEffectiveWins(t *testing.T) {
	rd := &v1alpha1.Rendered{
		Parameters:          &runtime.RawExtension{Raw: []byte(`{"name":"b","clusters":""}`)},
		EffectiveParameters: &runtime.RawExtension{Raw: []byte(`{"clusters":"apps-dev"}`)},
	}
	if p := targetclusters.Params(rd); p["clusters"] != "apps-dev" || p["name"] != "b" {
		t.Errorf("Params = %v", p)
	}
	if p := targetclusters.Params(nil); len(p) != 0 {
		t.Errorf("nil: %v", p)
	}
}

func TestCheck(t *testing.T) {
	rules := &v1alpha1.TargetClusters{Rules: []v1alpha1.TargetClusterRule{
		{Name: "apps-team", Groups: []string{"group:default/apps"}, Clusters: []string{"apps-*"}},
		{Name: "martin", Users: []string{"user:default/martin"}, Clusters: []string{"oidc-test1"}, Templates: []string{"minio-bucket"}},
		{Name: "nobody", Clusters: []string{"*"}},
	}}
	apps := []string{"group:default/apps"}
	for name, tc := range map[string]struct {
		mc       *v1alpha1.ManagementCluster
		by       string
		groups   []string
		template string
		clusters string
		want     string // "" = allowed, else part of why
	}{
		"no clusters named, no rules":   {cluster(nil), "user:default/dave", nil, "minio-bucket", "", ""},
		"no rules: only admins":         {cluster(nil), "user:default/dave", nil, "minio-bucket", "apps-dev", "only admins may name clusters on management cluster machinery-labul"},
		"group by pattern":              {cluster(rules), "user:default/anna", apps, "minio-bucket", "apps-dev,apps-prod", ""},
		"group, foreign cluster":        {cluster(rules), "user:default/anna", apps, "minio-bucket", "apps-dev,oidc-test1", "clusters=oidc-test1: user:default/anna may not name cluster oidc-test1"},
		"user rule":                     {cluster(rules), "user:default/martin", nil, "minio-bucket", "oidc-test1", ""},
		"user rule, other template":     {cluster(rules), "user:default/martin", nil, "other-bucket", "oidc-test1", "may not name cluster oidc-test1"},
		"rule without users and groups": {cluster(rules), "user:default/dave", nil, "minio-bucket", "x,y", "may not name clusters x, y"},
		"anonymous":                     {cluster(rules), "", nil, "minio-bucket", "apps-dev", "an anonymous orderer may not name"},
	} {
		t.Run(name, func(t *testing.T) {
			why, param := targetclusters.Check(tc.mc, tc.by, tc.groups, tc.template, map[string]any{"clusters": tc.clusters})
			if tc.want == "" {
				if why != "" {
					t.Errorf("refused: %s", why)
				}
				return
			}
			if !strings.Contains(why, tc.want) || param != "clusters" {
				t.Errorf("why %q (param %q), want %q", why, param, tc.want)
			}
		})
	}
}
