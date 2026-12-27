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
	// .params: what the service sent, overlaid with what the template was
	// rendered with (profile and template defaults), when the API said so.
	params := map[string]any{}
	if rd := o.EffectiveRendered(); rd != nil {
		if rd.Parameters != nil {
			_ = json.Unmarshal(rd.Parameters.Raw, &params)
		}
		if rd.EffectiveParameters != nil {
			eff := map[string]any{}
			if json.Unmarshal(rd.EffectiveParameters.Raw, &eff) == nil {
				maps.Copy(params, eff)
			}
		}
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
		values := mc.Spec.UsageValues
		if values == nil {
			values = map[string]string{}
		}
		cluster = map[string]any{"name": mc.Name, "lab": mc.Spec.Lab, "values": values}
	}
	owner := o.OwnerParameter()
	if owner == "" {
		owner = o.Status.Owner
	}
	ownerKind, ownerName := RefParts(owner)
	return Data{
		"order": map[string]any{
			"id": o.Name, "template": o.Spec.Template, "requestedBy": o.Spec.RequestedBy,
			"owner": owner, "ownerKind": ownerKind, "ownerName": ownerName, "readySince": readySince(o),
		},
		"params":  params,
		"xr":      xr,
		"live":    live,
		"cluster": cluster,
	}
}

// Part kinds, in the order Render joins them.
const (
	KindTemplate = "template"
	KindCluster  = "cluster"
	KindRuntime  = "runtime"
)

// Audiences of a part (#81): user-facing, for whoever consumes what the
// order built, and platform-facing, for admins and USAGE_PLATFORM_ROLES.
const (
	AudienceUser     = "user"
	AudiencePlatform = "platform"
)

// Part is one part of the usage text: its Kind (template, cluster,
// runtime), its Audience (user, platform), a plain-text Title and Markdown
// Text. Clients that show the parts apart (the UI: the template part
// first, the cluster part folded, the platform parts apart) use them;
// everyone else reads Render's joined text.
type Part struct {
	Kind     string
	Audience string
	Title    string
	Text     string
}

// Platform reports whether a part with audience a is platform-facing; an
// empty audience (a status from before #81) is user-facing.
func Platform(a string) bool { return a == AudiencePlatform }

// Render is the user-facing usage text of order o on cluster mc (nil:
// unknown): the template part, the cluster part, the runtime part. err is
// about the template and cluster parts only: a part that fails is left
// out, the others stay.
func Render(o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) (text string, err error) {
	parts, err := Parts(o, mc)
	return Join(parts), err
}

// Parts are the parts of the usage text, each bounded by MaxText: the
// template's (user, then platform), the cluster's (user, then platform),
// the runtime part (user). A part whose template is empty or renders to
// nothing is left out; the runtime part is always there.
func Parts(o *v1alpha1.Order, mc *v1alpha1.ManagementCluster) (parts []Part, err error) {
	var errs []error
	add := func(kind, audience, title, tmpl, what string) {
		if strings.TrimSpace(tmpl) == "" {
			return
		}
		text, terr := Execute(tmpl, DataFor(o, mc))
		if terr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, terr))
		} else if text != "" {
			parts = append(parts, Part{Kind: kind, Audience: audience, Title: title, Text: text})
		}
	}
	if rd := o.EffectiveRendered(); rd != nil {
		add(KindTemplate, AudienceUser, templateTitle(o), rd.Usage, "spec.usage of ClaimTemplate "+o.Spec.Template)
		add(KindTemplate, AudiencePlatform, templateTitle(o), rd.PlatformUsage, "spec.platformUsage of ClaimTemplate "+o.Spec.Template)
	}
	if mc != nil {
		add(KindCluster, AudienceUser, "Access to "+mc.Name, mc.Spec.Usage, "spec.usage of ManagementCluster "+mc.Name)
		add(KindCluster, AudiencePlatform, "ManagementCluster "+mc.Name, mc.Spec.PlatformUsage, "spec.platformUsage of ManagementCluster "+mc.Name)
	}
	parts = append(parts, Part{Kind: KindRuntime, Audience: AudienceUser, Title: "Status", Text: Runtime(o, mc)})
	for i := range parts {
		parts[i].Text = bound(parts[i].Text)
	}
	return parts, errors.Join(errs...)
}

// Join is the user-facing usage text of parts: the texts of the user
// parts, a blank line apart, bounded by MaxText.
func Join(parts []Part) string {
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		if !Platform(p.Audience) {
			texts = append(texts, p.Text)
		}
	}
	return bound(strings.Join(texts, "\n\n"))
}

func bound(text string) string {
	if len(text) > MaxText {
		return text[:MaxText] + "\n\n…"
	}
	return text
}

// templateTitle names what the order built: "MinioBucket dev-mcfly-usage",
// before the XR is known the template.
func templateTitle(o *v1alpha1.Order) string {
	if x := o.Status.XRRef; x != nil && x.Kind != "" {
		return x.Kind + " " + x.Name
	}
	return o.Spec.Template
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

// readySince is ReadySince as text, "" if never.
func readySince(o *v1alpha1.Order) string {
	t := ReadySince(o)
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// ReadySince is when the order last became Ready, the zero time if never.
//
// That is when the resource became Ready, not the latest Ready entry:
// notes within Ready (an extension, the owner) and a return to Ready from a
// pull request that was closed without touching the resource (a withdrawn
// or rejected teardown, a rejected change) do not restart it (#117).
func ReadySince(o *v1alpha1.Order) time.Time {
	h := o.Status.History
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Phase != v1alpha1.PhaseReady {
			continue
		}
		if i > 0 {
			switch h[i-1].Phase {
			case v1alpha1.PhaseReady, v1alpha1.PhaseTeardownPROpen, v1alpha1.PhaseChangePROpen:
				continue
			}
		}
		return h[i].Time.Time
	}
	// Only returns: the earliest Ready entry.
	for _, e := range h {
		if e.Phase == v1alpha1.PhaseReady {
			return e.Time.Time
		}
	}
	return time.Time{}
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

// RefParts splits a Backstage entity ref ([kind:][namespace/]name, e.g.
// user:default/mcfly) into its lower-case kind and its name, for templates
// that build a path from the owner (a Vault entry users/<name>/..., #82):
// text/template has no string functions. No kind gives "".
func RefParts(ref string) (kind, name string) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, ":"); i >= 0 {
		kind, ref = strings.ToLower(ref[:i]), ref[i+1:]
	}
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		ref = ref[i+1:]
	}
	return kind, ref
}
