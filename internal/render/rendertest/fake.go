// Package rendertest is a fake claim-machinery-api renderer that renders a
// VM order the way KCL xr-native-vm does: the XR in source_path with the
// order-id label and annotation, and for use_case dev a ScrapeConfig with a
// target-path.
package rendertest

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// Fake records the calls.
type Fake struct {
	mu sync.Mutex
	// Tokens are the caller tokens seen, in order.
	Tokens []string
	// Err, when set, is returned by Render.
	Err error
	// Identity is the template's identity-bound parameters.
	Identity map[string]string
	// Changeable is the templates' changeable parameters (ADR 0009).
	Changeable map[string]bool
	// Params are the parameters seen by Render, in order.
	Params []map[string]any
	// XR is the template's spec.xr; nil declares none.
	XR *render.XRType
	// Usage is every template's spec.usage, PlatformUsage its
	// spec.platformUsage.
	Usage         string
	PlatformUsage string
	// TemplateTokens are the caller tokens seen by Template, in order.
	TemplateTokens []string
	// Effective, when set, are the defaults RenderEffective reports on top
	// of the parameters it got (claim-machinery-api's answer field
	// parameters); unset, it reports none, like an API before v0.52.0.
	Effective map[string]any
	// others are templates besides the VM, see AddTemplate.
	others map[string]other
}

// other is a template the fake renders besides the VM.
type other struct {
	xr     *render.XRType
	render func(params map[string]any) string
}

// AddTemplate makes the fake answer for template name with spec.xr xr and
// render it with fn instead of as a VM (nil fn: as the VM); a template with
// fn has the spec.type name, one without stays xr-native-vm.
func (f *Fake) AddTemplate(name string, xr *render.XRType, fn func(params map[string]any) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.others == nil {
		f.others = map[string]other{}
	}
	f.others[name] = other{xr: xr, render: fn}
}

// Template returns the VM template's type and defaults.
func (f *Fake) Template(_ context.Context, name, token string) (*render.Template, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.TemplateTokens = append(f.TemplateTokens, token)
	xr := f.XR
	if o, ok := f.others[name]; ok {
		if o.render != nil {
			return &render.Template{Name: name, Type: name, XR: o.xr, Identity: f.Identity, Changeable: f.Changeable, Usage: f.Usage, PlatformUsage: f.PlatformUsage}, nil
		}
		xr = o.xr
	}
	return &render.Template{Name: name, Type: "xr-native-vm", XR: xr, Defaults: map[string]any{
		"templateName": "labda-vsphere", "use_case": "baseos", "size": "medium",
	}, Identity: f.Identity, Changeable: f.Changeable, Usage: f.Usage, PlatformUsage: f.PlatformUsage}, nil
}

// RenderEffective is Render plus Effective under params, nil without
// Effective.
func (f *Fake) RenderEffective(ctx context.Context, template string, params map[string]any, token string) (string, map[string]any, error) {
	out, err := f.Render(ctx, template, params, token)
	f.mu.Lock()
	defaults := f.Effective
	f.mu.Unlock()
	if err != nil || defaults == nil {
		return out, nil, err
	}
	eff := map[string]any{}
	maps.Copy(eff, defaults)
	maps.Copy(eff, params)
	return out, eff, nil
}

// Render renders a VM order from params.
func (f *Fake) Render(_ context.Context, template string, params map[string]any, token string) (string, error) {
	f.mu.Lock()
	f.Tokens = append(f.Tokens, token)
	f.Params = append(f.Params, params)
	err := f.Err
	o, isOther := f.others[template]
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	if isOther && o.render != nil {
		return o.render(params), nil
	}
	s := func(k, def string) string {
		if v, ok := params[k].(string); ok && v != "" {
			return v
		}
		return def
	}
	name := s("name", "demo")
	src := s("source_path", "clusters/labda/vsphere/machinery-orders-xrs/"+name+".yaml")
	id := s("order_id", "")
	// Like xr-native-vm: requested-by and owner only with requested_by.
	who := ""
	if rb := s("requested_by", ""); rb != "" {
		who = fmt.Sprintf("    stuttgart-things.com/requested-by: %s\n    stuttgart-things.com/owner: %s\n", rb, s("owner", rb))
	}
	out := fmt.Sprintf(`---
apiVersion: resources.stuttgart-things.com/v1alpha1
kind: NativeVsphereVM
metadata:
  name: %[1]s-vm
  namespace: default
  labels:
    stuttgart-things.com/order-id: %[2]s
  annotations:
    stuttgart-things.com/management-cluster: %[3]s
    stuttgart-things.com/source-path: %[4]s
    stuttgart-things.com/order-id: %[2]s
%[6]sspec:
  environmentConfig: %[5]s
  vm:
    name: %[1]s
`, name, id, s("management_cluster", "machinery"), src, s("environment_config", "labda"), who)
	if s("use_case", "baseos") == "dev" {
		out += fmt.Sprintf(`---
apiVersion: monitoring.coreos.com/v1alpha1
kind: ScrapeConfig
metadata:
  name: host-%[1]s
  annotations:
    stuttgart-things.com/target-path: clusters/labda/vsphere/sthings-infra/monitoring/host-%[1]s.yaml
    stuttgart-things.com/order-id: %[2]s
`, name, id)
	}
	return out, nil
}
