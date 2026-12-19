// Package targetclusters decides who may name which clusters in an order's
// cluster parameters (#106): xr-minio-bucket's `clusters` gives every
// named cluster its own MinIO user and keys in Vault under
// minio-buckets/clusters/<cluster>/, which that cluster's External Secrets
// read. A ManagementCluster's spec.targetClusters rules say who may do that
// for which cluster; the intake refuses an order naming a cluster its
// orderer may not use (403) before the order exists.
package targetclusters

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	v1alpha1 "github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// DefaultParameters are the parameters checked when the cluster lists none.
var DefaultParameters = []string{"clusters"}

// Parameters are the parameters of mc that name clusters.
func Parameters(mc *v1alpha1.ManagementCluster) []string {
	if mc != nil && mc.Spec.TargetClusters != nil && len(mc.Spec.TargetClusters.Parameters) > 0 {
		return mc.Spec.TargetClusters.Parameters
	}
	return DefaultParameters
}

// Named are the clusters an order names, by parameter, in the order the
// parameters list them: a string is split at commas, a list taken as it
// is; empty entries are dropped.
func Named(mc *v1alpha1.ManagementCluster, params map[string]any) map[string][]string {
	out := map[string][]string{}
	for _, p := range Parameters(mc) {
		var names []string
		switch v := params[p].(type) {
		case string:
			names = strings.Split(v, ",")
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok {
					names = append(names, s)
				} else if e != nil {
					names = append(names, fmt.Sprint(e))
				}
			}
		case []string:
			names = v
		}
		for _, n := range names {
			if n = strings.TrimSpace(n); n != "" && !slices.Contains(out[p], n) {
				out[p] = append(out[p], n)
			}
		}
	}
	return out
}

// Params are the rendered parameters (what the service sent), overlaid
// with the effective ones claim-machinery-api answered (profile and
// template defaults included, v0.52.0+), so a default cluster counts too.
func Params(rd *v1alpha1.Rendered) map[string]any {
	out := map[string]any{}
	if rd == nil {
		return out
	}
	if rd.Parameters != nil && len(rd.Parameters.Raw) > 0 {
		_ = json.Unmarshal(rd.Parameters.Raw, &out)
	}
	if rd.EffectiveParameters != nil && len(rd.EffectiveParameters.Raw) > 0 {
		eff := map[string]any{}
		if json.Unmarshal(rd.EffectiveParameters.Raw, &eff) == nil {
			for k, v := range eff {
				out[k] = v
			}
		}
	}
	return out
}

// Allows reports whether rule r lets by (with its groups) name cluster on
// an order of template.
func Allows(r v1alpha1.TargetClusterRule, by string, groups []string, template, cluster string) bool {
	who := (by != "" && slices.Contains(r.Users, by)) ||
		slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(r.Groups, g) })
	if !who || (len(r.Templates) > 0 && !slices.Contains(r.Templates, template)) {
		return false
	}
	return slices.ContainsFunc(r.Clusters, func(p string) bool {
		ok, err := path.Match(p, cluster)
		return err == nil && ok
	})
}

// Check returns "" when by may name every cluster the order's params name
// on mc, else why not, and the parameter that names the first refused
// cluster. Admins are not checked (the caller decides).
func Check(mc *v1alpha1.ManagementCluster, by string, groups []string, template string, params map[string]any) (why, param string) {
	named := Named(mc, params)
	for _, p := range Parameters(mc) {
		var refused []string
		for _, cl := range named[p] {
			if !allowed(mc, by, groups, template, cl) {
				refused = append(refused, cl)
			}
		}
		if len(refused) == 0 {
			continue
		}
		if mc.Spec.TargetClusters == nil || len(mc.Spec.TargetClusters.Rules) == 0 {
			return fmt.Sprintf("%s=%s: only admins may name clusters on management cluster %s (no spec.targetClusters.rules); leave %s empty or ask the platform team",
				p, strings.Join(refused, ","), mc.Name, p), p
		}
		return fmt.Sprintf("%s=%s: %s may not name %s on management cluster %s (spec.targetClusters.rules: GET /api/v1/management-clusters); leave %s empty or ask the cluster's team",
			p, strings.Join(refused, ","), orNobody(by), plural(refused), mc.Name, p), p
	}
	return "", ""
}

func allowed(mc *v1alpha1.ManagementCluster, by string, groups []string, template, cluster string) bool {
	if mc.Spec.TargetClusters == nil {
		return false
	}
	return slices.ContainsFunc(mc.Spec.TargetClusters.Rules, func(r v1alpha1.TargetClusterRule) bool {
		return Allows(r, by, groups, template, cluster)
	})
}

func plural(cs []string) string {
	if len(cs) == 1 {
		return "cluster " + cs[0]
	}
	return "clusters " + strings.Join(cs, ", ")
}

func orNobody(s string) string {
	if s == "" {
		return "an anonymous orderer"
	}
	return s
}
