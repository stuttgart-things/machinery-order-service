// Package usage renders how to use what an order built (#72), one text for
// every client (UI, REST, gRPC, claims CLI, Backstage) so they cannot drift
// apart. It is put together from
//
//   - the template part: the ClaimTemplate's spec.usage
//     (claim-machinery-api#198), kept in the order's rendered.usage,
//   - the cluster part: the ManagementCluster's spec.usage,
//   - the runtime part: the order's XR and live status, written here.
//
// The template and cluster parts are Go text/templates over Data. It never holds secrets,
// only where to get them; the live status machinery reports holds none.
package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// MaxText bounds a rendered usage text.
const MaxText = 16 << 10

// Data is what a usage template sees, with lower-case keys as in the rest
// of the stack's templates: {{ .params.name }}, {{ .live.info.namespace }}.
type Data map[string]any

// DataFor collects the template data of order o on cluster mc.
func DataFor(o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) Data {
	params := map[string]any{}
	if rd := o.EffectiveRendered(); rd != nil && rd.Parameters != nil {
		_ = json.Unmarshal(rd.Parameters.Raw, &params)
	}
	xr := map[string]any{}
	if x := o.Status.XRRef; x != nil {
		xr = map[string]any{"apiVersion": x.APIVersion, "kind": x.Kind, "name": x.Name, "namespace": x.Namespace}
	}
	live := map[string]any{"info": map[string]string{}}
	if l := o.Status.Live; l != nil {
		info := l.Info
		if info == nil {
			info = map[string]string{}
		}
		live = map[string]any{"found": l.Found, "ready": l.Ready, "statusMessage": l.StatusMessage, "address": l.Address, "info": info}
	}
	cluster := map[string]any{}
	if mc != nil {
		cluster = map[string]any{"name": mc.Name, "lab": mc.Spec.Lab}
	}
	owner := o.OwnerParameter()
	if owner == "" {
		owner = o.Status.Owner
	}
	return Data{
		"order": map[string]any{
			"id": o.Name, "template": o.Spec.Template, "requestedBy": o.Spec.RequestedBy,
			"owner": owner, "readySince": readySince(o),
		},
		"params":  params,
		"xr":      xr,
		"live":    live,
		"cluster": cluster,
	}
}

// Render is the usage text of order o on cluster mc (nil: unknown): the
// template part, the cluster part, the runtime part. err is about the
// template and cluster parts only: a part that fails is left out, the
// others stay.
func Render(o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) (text string, err error) {
	var parts []string
	var errs []error
	add := func(tmpl, what string) {
		if strings.TrimSpace(tmpl) == "" {
			return
		}
		part, terr := Execute(tmpl, DataFor(o, mc))
		if terr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, terr))
		} else if part != "" {
			parts = append(parts, part)
		}
	}
	if rd := o.EffectiveRendered(); rd != nil {
		add(rd.Usage, "spec.usage of ClaimTemplate "+o.Spec.Template)
	}
	if mc != nil {
		add(mc.Spec.Usage, "spec.usage of ManagementCluster "+mc.Name)
	}
	err = errors.Join(errs...)
	parts = append(parts, Runtime(o, mc))
	text = strings.Join(parts, "\n\n")
	if len(text) > MaxText {
		text = text[:MaxText] + "\n\n…"
	}
	return text, err
}

// Execute renders one usage template. A missing key is an empty string,
// not "<no value>": a field machinery does not report yet stays blank.
func Execute(tmpl string, d Data) (string, error) {
	t, err := template.New("usage").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := t.Execute(&limited{w: &b, n: MaxText + 1}, d); err != nil {
		return "", err
	}
	return strings.ReplaceAll(strings.TrimSpace(b.String()), "<no value>", ""), nil
}

// Runtime is the part every order has: the XR, where it runs, since when
// it is Ready, and what machinery reports about it.
func Runtime(o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) string {
	var b strings.Builder
	what := "Order " + o.Name
	if x := o.Status.XRRef; x != nil && x.Kind != "" {
		what = fmt.Sprintf("**%s `%s`**", x.Kind, x.Name)
		if x.Namespace != "" {
			what += fmt.Sprintf(" in namespace `%s`", x.Namespace)
		}
	}
	b.WriteString(what)
	name := o.Spec.Placement.ManagementCluster
	if mc != nil {
		name = mc.Name
	}
	if name != "" {
		fmt.Fprintf(&b, " on ManagementCluster `%s`", name)
		if mc != nil && mc.Spec.Lab != "" {
			fmt.Fprintf(&b, " (%s)", mc.Spec.Lab)
		}
	}
	if since := readySince(o); since != "" {
		b.WriteString(", Ready since " + since)
	}
	b.WriteString(".")
	if l := o.Status.Live; l != nil {
		if l.Address != "" {
			fmt.Fprintf(&b, "\n\n- Address: `%s`", l.Address)
		}
		keys := slices.Sorted(maps.Keys(l.Info))
		for i, k := range keys {
			if i == 0 && l.Address == "" {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "\n- %s: `%s`", k, l.Info[k])
		}
	}
	return b.String()
}

// readySince is the time of the last Ready transition, "" if none.
func readySince(o *v1alpha1.Order) string {
	for i := len(o.Status.History) - 1; i >= 0; i-- {
		if h := o.Status.History[i]; h.Phase == v1alpha1.PhaseReady {
			return h.Time.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

// limited stops a template that writes without end.
type limited struct {
	w *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.w.Len()+len(p) > l.n {
		return 0, fmt.Errorf("usage text longer than %d bytes", MaxText)
	}
	return l.w.Write(p)
}
