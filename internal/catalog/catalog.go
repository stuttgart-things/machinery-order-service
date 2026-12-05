// Package catalog is the template catalog the service passes through
// (machinery-order-service#51): claim-machinery-api's templates as the caller
// sees them, each with the management clusters it can be ordered on.
//
// The list and the effective schema come from claim-machinery-api with the
// caller's own bearer token, so its role filter and profiles apply
// (claim-machinery-api#154); nothing is cached, so nothing is shared between
// tokens. The service only takes away: a template no management cluster
// takes is dropped, and every template gets managementClusters.
//
// The templates are read from the service's claim-machinery-api
// (CLAIM_API_URL) only, also for a ManagementCluster that renders with its
// own (spec.render.claimApiUrl): such a cluster is judged by the service's
// templates and schema. A staging cluster may have that until it gets its
// own order service; once no cluster has its own claim-machinery-api, the
// difference is gone. A cluster-specific read comes when a cluster needs it.
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/capabilities"
	"github.com/stuttgart-things/machinery-order-service/internal/clusterhealth"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// Source reads the templates with the caller's token. *render.Client
// implements it.
type Source interface {
	ListTemplates(ctx context.Context, callerToken string) ([]json.RawMessage, error)
	GetTemplate(ctx context.Context, name, callerToken string) (json.RawMessage, error)
}

// Cluster is a management cluster a template can be ordered on.
type Cluster struct {
	Name string `json:"name"`
	Lab  string `json:"lab,omitempty"`
	// Ready is false while the cluster's last health check says it is not
	// ready (a recent Ready=False): an order is refused with 409 until it
	// is again. Clients should show it rather than hide the cluster.
	Ready        bool   `json:"ready"`
	ReadyMessage string `json:"readyMessage,omitempty"`
	// PlacementPriority is the cluster's spec.placementPriority: the
	// service places an order that names no cluster on the ready one with
	// the highest, then by name (docs/adr/0005-placement.md).
	PlacementPriority int32 `json:"placementPriority,omitempty"`
}

// Template is what the catalog reads of a template: its name, the XR it
// declares, and the management_cluster parameter as the caller's profile
// leaves it.
type Template struct {
	Name string
	// XR is spec.xr (render.DeclaredXR); nil when the template declares none.
	XR *render.XRType
	// ClusterValues are the management_cluster values the caller may send,
	// nil when any value goes (see Parse).
	ClusterValues []string
	// NotOrderable: claim-machinery-api says the caller may not order it
	// (mayOrder false). Its detail serves such a template all the same; its
	// list leaves it out, and so does the catalog, list and detail alike.
	NotOrderable bool
}

// Parse reads a template as claim-machinery-api serves it.
//
// management_cluster limits the clusters only where the caller's profile
// limits it: a fixed value (a profile's fixed or hidden: claim-machinery-api
// replaces whatever is sent with the default) allows only that value, an
// enum only its values. A template's own hidden default does not limit: the
// service sends the cluster's name, and the template takes it.
func Parse(raw []byte) (*Template, error) {
	var t struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		MayOrder *bool `json:"mayOrder"`
		Spec     struct {
			Parameters []struct {
				Name    string   `json:"name"`
				Default any      `json:"default"`
				Enum    []string `json:"enum"`
				Fixed   bool     `json:"fixed"`
			} `json:"parameters"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("decoding the template: %w", err)
	}
	xr, err := render.DeclaredXR(raw)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", t.Metadata.Name, err)
	}
	out := &Template{Name: t.Metadata.Name, XR: xr, NotOrderable: t.MayOrder != nil && !*t.MayOrder}
	for _, p := range t.Spec.Parameters {
		if p.Name != intake.ParamManagementCluster {
			continue
		}
		switch {
		case p.Fixed:
			// the default wins over an enum the profile kept; a fixed
			// parameter without a default allows only "", which no
			// cluster sends: the template is offered nowhere
			v := ""
			if p.Default != nil {
				v = fmt.Sprint(p.Default)
			}
			out.ClusterValues = []string{v}
		case len(p.Enum) > 0:
			out.ClusterValues = slices.Clone(p.Enum)
		}
	}
	return out, nil
}

// Clusters are the management clusters t can be ordered on, by name:
//   - none when the caller may not order t at all (NotOrderable);
//   - not cordoned;
//   - the management_cluster value the service sends for it
//     (intake.ClusterParam) is one the caller may send (ClusterValues);
//   - the declared XR's kind is in its allowedKinds, if it has any; a
//     template that declares no XR is not ordered on a cluster with
//     allowedKinds (the intake refuses an XR it cannot check, too);
//   - the declared XR is one the cluster can build (capabilities.Check:
//     unknown or stale capabilities let it through, as at the intake);
//   - it is open to the caller (open; nil = every cluster): an admin, or
//     no spec.orderRoles, or one of them (docs/adr/0005-placement.md).
//
// A cluster that is not ready stays in the list with Ready false.
func Clusters(t *Template, mcs []v1alpha1.ManagementCluster, now time.Time, open func(*v1alpha1.ManagementCluster) bool) []Cluster {
	out := []Cluster{}
	if t.NotOrderable {
		return out
	}
	for i := range mcs {
		mc := &mcs[i]
		if mc.Spec.Cordoned {
			continue
		}
		if open != nil && !open(mc) {
			continue
		}
		if t.ClusterValues != nil && !slices.Contains(t.ClusterValues, intake.ClusterParam(mc)) {
			continue
		}
		if t.XR == nil {
			if len(mc.Spec.AllowedKinds) > 0 {
				continue
			}
		} else {
			xr := capabilities.XR{APIVersion: t.XR.APIVersion, Kind: t.XR.Kind}
			if capabilities.Allowed(mc, xr) != "" || capabilities.Check(mc, xr, now) != "" {
				continue
			}
		}
		c := Cluster{Name: mc.Name, Lab: mc.Spec.Lab, Ready: true, PlacementPriority: mc.Spec.PlacementPriority}
		if blocked, why := clusterhealth.Blocking(mc, now); blocked {
			c.Ready, c.ReadyMessage = false, why
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Placement is where the service would place an order of a template for
// the caller when the order names no management cluster
// (docs/adr/0005-placement.md). ManagementCluster is empty when no cluster
// is a candidate now; Reason says why either way.
type Placement struct {
	ManagementCluster string `json:"managementCluster,omitempty"`
	Reason            string `json:"reason"`
}

// What names what t orders in a placement reason: its declared kind, else
// the template.
func (t *Template) What() string {
	if t.XR != nil {
		return t.XR.Kind
	}
	return "template " + t.Name
}

// Place picks the management cluster for an order of t among cs (Clusters
// for the caller): the ready ones, the highest PlacementPriority first,
// then by name. A placement without a cluster when none is ready.
func Place(t *Template, cs []Cluster) Placement {
	var ready, down []Cluster
	for _, c := range cs {
		if c.Ready {
			ready = append(ready, c)
		} else {
			down = append(down, c)
		}
	}
	if len(ready) == 0 {
		why := fmt.Sprintf("no management cluster accepts %s for your roles", t.What())
		if len(down) > 0 {
			names := make([]string, 0, len(down))
			for _, c := range down {
				names = append(names, c.Name)
			}
			why += fmt.Sprintf(" (not ready: %s)", strings.Join(names, ", "))
		}
		return Placement{Reason: why}
	}
	sort.SliceStable(ready, func(i, j int) bool {
		if ready[i].PlacementPriority != ready[j].PlacementPriority {
			return ready[i].PlacementPriority > ready[j].PlacementPriority
		}
		return ready[i].Name < ready[j].Name
	})
	best := ready[0]
	if len(ready) == 1 {
		return Placement{ManagementCluster: best.Name, Reason: fmt.Sprintf("the only ready management cluster that takes %s for you", t.What())}
	}
	why := fmt.Sprintf("placementPriority %d, the highest of %d ready management clusters that take %s for you", best.PlacementPriority, len(ready), t.What())
	if ready[1].PlacementPriority == best.PlacementPriority {
		why += "; the first by name among those with this priority"
	}
	return Placement{ManagementCluster: best.Name, Reason: why}
}

// Field is the key the catalog adds to every template: the clusters.
const Field = "managementClusters"

// PlacementField is the key of the template's Placement.
const PlacementField = "placement"

// Decorate returns the template with Field set to cs and PlacementField to
// p (left out when nil); every other value stays as claim-machinery-api
// wrote it (the top-level keys come back sorted).
func Decorate(raw []byte, cs []Cluster, p *Placement) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decoding the template: %w", err)
	}
	b, err := json.Marshal(cs)
	if err != nil {
		return nil, err
	}
	m[Field] = b
	if p != nil {
		if b, err = json.Marshal(p); err != nil {
			return nil, err
		}
		m[PlacementField] = b
	}
	return json.Marshal(m)
}
