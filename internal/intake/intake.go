// Package intake turns an Order into rendered files and a pull request: the
// parameters the placement adds, the render through claim-machinery-api, the
// XR reference, and the branch/title/body conventions of the claims CLI
// (stuttgart-things/claims#92), so the existing checks treat the PR like a
// create-vm PR.
package intake

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/layout"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/yamledit"
)

// Parameters the service sets from the order and its placement; an orderer
// may not set them.
const (
	ParamOrderID           = "order_id"
	ParamManagementCluster = "management_cluster"
	ParamSourcePath        = "source_path"
	ParamEnvironmentConfig = "environment_config"
	// ParamRequestedBy is the orderer. The service fills it from
	// spec.requestedBy; the templates derive the requested-by and owner
	// annotations from it.
	ParamRequestedBy = "requested_by"
)

// dnsLabel is a name that is a file name, a branch suffix and part of an
// object name at once.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`)

// Reserved are the parameters the service owns.
var Reserved = []string{ParamOrderID, ParamManagementCluster, ParamSourcePath, ParamEnvironmentConfig}

// NewOrderID returns a fresh order ID, ord-<12 hex>. It is the Order's name.
func NewOrderID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "ord-" + hex.EncodeToString(b)
}

// Renderer is what intake needs from claim-machinery-api. *render.Client
// implements it.
type Renderer interface {
	Render(ctx context.Context, template string, params map[string]any, callerToken string) (string, error)
	Template(ctx context.Context, name, callerToken string) (*render.Template, error)
}

// EffectiveRenderer is a Renderer that also returns the parameters the
// template was rendered with (render.Client.RenderEffective); Render keeps
// them in rendered.effectiveParameters for the usage text.
type EffectiveRenderer interface {
	RenderEffective(ctx context.Context, template string, params map[string]any, callerToken string) (string, map[string]any, error)
}

// For returns the renderer for mc's orders: r itself, or a copy of it
// pointed at the cluster's own claim-machinery-api when the cluster names
// one (spec.render.claimApiUrl) and r is a *render.Client.
func For(r Renderer, mc *v1alpha1.ManagementCluster) Renderer {
	if mc == nil || mc.Spec.Render.ClaimAPIURL == "" {
		return r
	}
	if c, ok := r.(*render.Client); ok {
		return c.WithBaseURL(mc.Spec.Render.ClaimAPIURL)
	}
	return r
}

// ClusterParam is the management_cluster parameter the service sends for
// mc's orders: spec.render.clusterName, else the ManagementCluster's name.
func ClusterParam(mc *v1alpha1.ManagementCluster) string {
	if c := mc.Spec.Render.ClusterName; c != "" {
		return c
	}
	return mc.Name
}

// InvalidError is an order that cannot be rendered as given (the orderer's
// fault).
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// RenderStatus is how to answer a client whose request failed in Render
// (POST /api/v1/orders, the test render of POST /api/v1/adopt): the HTTP
// status, the message and, for invalid parameters, the fields.
//
// The request's fault (InvalidError, a 4xx of claim-machinery-api) keeps
// its 4xx; a 404 is an unknown template. claim-machinery-api's own trouble
// (5xx, no answer) is not the caller's: 503 when it answered 503, 502
// otherwise, with the cause in the message (machinery-order-service#44).
func RenderStatus(err error, template string) (status int, msg string, fields map[string]string) {
	var ie *InvalidError
	var ae *render.APIError
	switch {
	case errors.As(err, &ie):
		return http.StatusBadRequest, ie.Msg, nil
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return http.StatusBadRequest, fmt.Sprintf("unknown template %q", template), nil
	case errors.As(err, &ae) && ae.Status/100 == 4:
		return ae.Status, ae.Message, ae.Fields
	case errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable:
		return http.StatusServiceUnavailable, err.Error(), nil
	}
	return http.StatusBadGateway, err.Error(), nil
}

// UserParameters decodes spec.parameters.
func UserParameters(o *v1alpha1.Order) (map[string]any, error) {
	return decode(o.Spec.Parameters)
}

// Decode decodes a parameters object (spec.parameters, rendered.parameters).
func Decode(raw *runtime.RawExtension) (map[string]any, error) { return decode(raw) }

func decode(raw *runtime.RawExtension) (map[string]any, error) {
	out := map[string]any{}
	if raw == nil || len(raw.Raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw.Raw, &out); err != nil {
		return nil, &InvalidError{Msg: fmt.Sprintf("parameters must be a JSON object: %v", err)}
	}
	return out, nil
}

// Encode turns parameters into a RawExtension.
func Encode(params map[string]any) (*runtime.RawExtension, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return &runtime.RawExtension{Raw: raw}, nil
}

// FileName is the order's file in the cluster's ordersPath (#38):
// <name>-<kind>.yaml with the kind of the XR the template declares
// (spec.xr, lower case), so a VM and a bucket of the same name live side by
// side; <name>.yaml when the template declares none (kind "").
func FileName(name, kind string) string {
	if kind == "" {
		return name + ".yaml"
	}
	return name + "-" + strings.ToLower(kind) + ".yaml"
}

// Parameters are the orderer's parameters plus what the order and its
// management cluster add: order_id, management_cluster, requested_by (from
// spec.requestedBy) and, when the cluster names them, source_path and
// environment_config. kind is the XR kind the template declares ("" =
// none), see FileName.
func Parameters(o *v1alpha1.Order, mc *v1alpha1.ManagementCluster, kind string) (map[string]any, error) {
	params, err := UserParameters(o)
	if err != nil {
		return nil, err
	}
	for _, k := range Reserved {
		if _, ok := params[k]; ok {
			return nil, &InvalidError{Msg: fmt.Sprintf("parameter %s is set by the service; leave it out", k)}
		}
	}
	if rb := o.Spec.RequestedBy; rb != "" {
		if v, ok := params[ParamRequestedBy]; ok && v != rb {
			return nil, &InvalidError{Msg: fmt.Sprintf("parameter %s is the orderer (%s); leave it out", ParamRequestedBy, rb)}
		}
		params[ParamRequestedBy] = rb
	}
	params[ParamOrderID] = o.Name
	params[ParamManagementCluster] = ClusterParam(mc)
	if dir := strings.TrimRight(mc.Spec.GitOps.OrdersPath, "/"); dir != "" {
		name, _ := params["name"].(string)
		if name == "" {
			return nil, &InvalidError{Msg: "parameter name is required: it names the order's file"}
		}
		if !dnsLabel.MatchString(name) {
			return nil, &InvalidError{Msg: fmt.Sprintf("name %q: want lower-case letters, digits and '-', at most 50 characters", name)}
		}
		p := path.Join(dir, FileName(name, kind))
		if err := layout.ValidatePath(p); err != nil {
			return nil, &InvalidError{Msg: fmt.Sprintf("name %q: %v", name, err)}
		}
		params[ParamSourcePath] = p
	}
	if ec := mc.Spec.Render.EnvironmentConfig; ec != "" {
		params[ParamEnvironmentConfig] = ec
	}
	return params, nil
}

// Render renders the order for its management cluster. callerToken is the
// orderer's bearer token ("" = the service's own).
//
// The template is read first (with the same token) when the cluster names
// an ordersPath, for the kind in the file name (#38), or when requested_by
// may have to be left out: with the service's own token, requested_by is
// left out when the template binds it to the login, because
// claim-machinery-api with order auth refuses a value that is not the
// caller's, and the caller is then the service.
func Render(ctx context.Context, r Renderer, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster, callerToken string) (*v1alpha1.Rendered, error) {
	r = For(r, mc)
	var tmpl *render.Template
	template := func() (*render.Template, error) {
		if tmpl == nil {
			t, err := r.Template(ctx, o.Spec.Template, callerToken)
			if err != nil {
				return nil, err
			}
			tmpl = t
		}
		return tmpl, nil
	}
	kind := ""
	if mc.Spec.GitOps.OrdersPath != "" {
		t, err := template()
		if err != nil {
			return nil, err
		}
		if t.XR != nil {
			kind = t.XR.Kind
		}
	}
	params, err := Parameters(o, mc, kind)
	if err != nil {
		return nil, err
	}
	if _, ok := params[ParamRequestedBy]; ok && callerToken == "" {
		t, err := template()
		if err != nil {
			return nil, err
		}
		if t.Identity[ParamRequestedBy] != "" {
			delete(params, ParamRequestedBy)
		}
	}
	var out string
	var effective map[string]any
	if er, ok := r.(EffectiveRenderer); ok {
		out, effective, err = er.RenderEffective(ctx, o.Spec.Template, params, callerToken)
	} else {
		out, err = r.Render(ctx, o.Spec.Template, params, callerToken)
	}
	if err != nil {
		return nil, err
	}
	files, err := layout.Plan(out)
	if err != nil {
		return nil, &InvalidError{Msg: fmt.Sprintf("template %s: %v", o.Spec.Template, err)}
	}
	if _, ok := layout.XR(files); !ok {
		return nil, &InvalidError{Msg: fmt.Sprintf("template %s: no document names its own file (%s)", o.Spec.Template, layout.AnnotationSourcePath)}
	}
	if err := annotateTemplate(files, o.Spec.Template); err != nil {
		return nil, &InvalidError{Msg: fmt.Sprintf("template %s: %v", o.Spec.Template, err)}
	}
	raw, err := Encode(params)
	if err != nil {
		return nil, err
	}
	rd := &v1alpha1.Rendered{Parameters: raw, RenderedAt: metav1.NewTime(time.Now().UTC().Truncate(time.Second))}
	if effective != nil {
		if rd.EffectiveParameters, err = Encode(effective); err != nil {
			return nil, err
		}
	}
	// The template part of the usage text (#72), kept with the render so
	// the controller needs no token for it later. Not worth failing the
	// order over: without it the text has the cluster and runtime parts.
	if t, err := template(); err == nil {
		rd.Usage, rd.PlatformUsage = t.Usage, t.PlatformUsage
	}
	for _, f := range files {
		rd.Files = append(rd.Files, v1alpha1.RenderedFile{Path: f.Path, Content: f.Content()})
	}
	return rd, nil
}

// annotateTemplate records the template on the XR document (the one
// layout.XR picks), so an Order recovered from git knows it (#4823).
func annotateTemplate(files []layout.File, template string) error {
	for i := range files {
		for j := range files[i].Documents {
			d := &files[i].Documents[j]
			if d.Annotations[layout.AnnotationSourcePath] == "" {
				continue
			}
			out, _, err := yamledit.SetMetadata(d.Content, "annotations", v1alpha1.TemplateKey, template)
			if err != nil {
				return fmt.Errorf("%s %s: %w", d.Kind, d.Name, err)
			}
			d.Content = out
			d.Annotations[v1alpha1.TemplateKey] = template
			return nil
		}
	}
	return nil
}

// Files re-reads the rendered files into documents.
func Files(rd *v1alpha1.Rendered) ([]layout.File, error) {
	var out []layout.File
	for _, f := range rd.Files {
		docs, err := layout.SplitDocuments(f.Content)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Path, err)
		}
		out = append(out, layout.File{Path: f.Path, Documents: docs})
	}
	return out, nil
}

// XRRef names the order's XR.
func XRRef(rd *v1alpha1.Rendered) (*v1alpha1.ObjectRef, error) {
	files, err := Files(rd)
	if err != nil {
		return nil, err
	}
	xr, ok := layout.XR(files)
	if !ok {
		return nil, fmt.Errorf("no document names its own file (%s)", layout.AnnotationSourcePath)
	}
	return &v1alpha1.ObjectRef{APIVersion: xr.APIVersion, Kind: xr.Kind, Name: xr.Name, Namespace: xr.Namespace}, nil
}

// XREnvironment is the rendered XR's spec.environmentConfig, "" when it has
// none or it is not a string. The capabilities check matches it against the
// cluster's EnvironmentConfig labels (#32, machinery#117).
func XREnvironment(rd *v1alpha1.Rendered) string {
	files, err := Files(rd)
	if err != nil {
		return ""
	}
	xr, ok := layout.XR(files)
	if !ok {
		return ""
	}
	var doc struct {
		Spec struct {
			EnvironmentConfig any `yaml:"environmentConfig"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(xr.Content), &doc); err != nil {
		return ""
	}
	env, _ := doc.Spec.EnvironmentConfig.(string)
	return env
}

// Paths are the files' paths.
func Paths(rd *v1alpha1.Rendered) []string {
	out := make([]string, 0, len(rd.Files))
	for _, f := range rd.Files {
		out = append(out, f.Path)
	}
	return out
}

// Convention is the branch, title and body of an order's pull request.
type Convention struct {
	Branch string
	Title  string
	Body   string
}

// LegacyPath returns the order's XR file (source_path) and where it would
// have gone before #38, <ordersPath>/<name>.yaml, when that differs; both ""
// when it does not (no kind in the name, or no source_path). Delivery
// refuses the order when the legacy file holds an XR of the same kind and
// name, as the file name alone did before.
func LegacyPath(rd *v1alpha1.Rendered) (file, legacy string) {
	params, err := decode(rd.Parameters)
	if err != nil {
		return "", ""
	}
	src, _ := params[ParamSourcePath].(string)
	name, _ := params["name"].(string)
	if src == "" || name == "" {
		return "", ""
	}
	if l := path.Join(path.Dir(src), name+".yaml"); l != src {
		return src, l
	}
	return "", ""
}

// ConventionFor follows the claims CLI (cmd/render_layout.go conventionFor),
// which follows the Backstage templates: a VM order like create-vm's (branch
// vm-<name>, "feat(machinery): VM <name> (<use case>, <lab>) (MERGE = BAU)"),
// anything else as claim-<template>-<name>. tmpl may be nil.
func ConventionFor(o *v1alpha1.Order, rd *v1alpha1.Rendered, tmpl *render.Template) (Convention, error) {
	params, err := decode(rd.Parameters)
	if err != nil {
		return Convention{}, err
	}
	param := func(names ...string) string {
		for _, n := range names {
			if v, ok := params[n]; ok && fmt.Sprintf("%v", v) != "" {
				return fmt.Sprintf("%v", v)
			}
		}
		if tmpl != nil {
			for _, n := range names {
				if v, ok := tmpl.Defaults[n]; ok && fmt.Sprintf("%v", v) != "" {
					return fmt.Sprintf("%v", v)
				}
			}
		}
		return ""
	}
	files, err := Files(rd)
	if err != nil {
		return Convention{}, err
	}
	xr, _ := layout.XR(files)
	name := param("name")
	if name == "" {
		name = strings.TrimSuffix(xr.Name, "-vm")
	}

	var list strings.Builder
	for _, f := range rd.Files {
		_, _ = fmt.Fprintf(&list, "- `%s`\n", f.Path)
	}
	footer := fmt.Sprintf("\nOrder ID: `%s`", o.Name)
	if o.Spec.RequestedBy != "" {
		footer += fmt.Sprintf(" · requested by `%s`", o.Spec.RequestedBy)
	}
	if o.Spec.Reason != "" {
		footer += "\n\nReason: " + o.Spec.Reason
	}
	footer += "\n\n---\n*Generated by machinery-order-service*\n"

	if tmpl != nil && tmpl.Type == "xr-native-vm" {
		lab := param("templateName", "lab")
		useCase := param("use_case")
		size := param("size")
		cluster := xr.Annotations[layout.AnnotationManagementCluster]
		ordersDir := path.Dir(xr.Annotations[layout.AnnotationSourcePath])

		var b strings.Builder
		_, _ = fmt.Fprintf(&b, "Order for the VM `%s`, written by machinery-order-service from the claim-machinery-api template `%s`.\n\n", name, o.Spec.Template)
		b.WriteString("| Decision | Value |\n|---|---|\n")
		_, _ = fmt.Fprintf(&b, "| Lab | `%s` |\n| Size | `%s` |\n| Use case | `%s` |\n\n", lab, size, useCase)
		_, _ = fmt.Fprintf(&b, "**Merging builds the VM.** Flux applies the order on `%s`, Crossplane creates the VM, "+
			"and its AnsibleRun sets it up once it has an address. The address is in the XR's status "+
			"(`kubectl get nativeproxmoxvm,nativevspherevm %s` on `%s`) and `ssh sthings@IP` works with the address from there.\n\n",
			cluster, xr.Name, cluster)
		_, _ = fmt.Fprintf(&b, "This Kustomization does not prune, and the order carries `prune: disabled`. "+
			"Removing the VM is a deliberate two-step, see `%s/README.md`.\n\n", ordersDir)
		b.WriteString("Files:\n\n")
		b.WriteString(list.String())
		b.WriteString(footer)
		return Convention{
			Branch: "vm-" + name,
			Title:  fmt.Sprintf("feat(machinery): VM %s (%s, %s) (MERGE = BAU)", name, useCase, lab),
			Body:   b.String(),
		}, nil
	}

	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Rendered by machinery-order-service from the claim-machinery-api template `%s`.\n\nFiles:\n\n", o.Spec.Template)
	b.WriteString(list.String())
	b.WriteString(footer)
	return Convention{
		Branch: fmt.Sprintf("claim-%s-%s", o.Spec.Template, name),
		Title:  fmt.Sprintf("feat(claims): %s %s", o.Spec.Template, name),
		Body:   b.String(),
	}, nil
}

// TeardownLabel is the label of a delete-claim pull request, as claims
// delete and the fleet repo's dispatch-delete-claim.yaml set it.
const TeardownLabel = "delete-claim"

// TeardownConventionFor is the delete-claim pull request that removes what o
// built (docs/adr/0003-teardown.md). The branch prefix delete-claim/ is what
// the fleet repo's pr-claim-delete.yaml gates and delete-claim-xr.yaml acts
// on after the merge; title and label follow claims delete.
func TeardownConventionFor(o *v1alpha1.Order, files []string) Convention {
	x := o.Status.XRRef
	ns := x.Namespace
	if ns == "" {
		ns = "default"
	}
	t := o.Spec.Teardown
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Tears down order `%s`: removes the claim file of\n\n", o.Name)
	b.WriteString("| | |\n|---|---|\n")
	_, _ = fmt.Fprintf(&b, "| Kind | `%s` |\n| Name | `%s/%s` |\n", x.Kind, ns, x.Name)
	if d := o.Status.Delivery; d != nil && d.PullRequest != nil {
		_, _ = fmt.Fprintf(&b, "| Ordered in | %s |\n", d.PullRequest.URL)
	}
	if o.Spec.RequestedBy != "" {
		_, _ = fmt.Fprintf(&b, "| Ordered by | `%s` |\n", o.Spec.RequestedBy)
	}
	if t != nil && t.RequestedBy != "" {
		_, _ = fmt.Fprintf(&b, "| Requested by | `%s` |\n", t.RequestedBy)
	}
	b.WriteString("\n")
	if t != nil && t.Reason != "" {
		_, _ = fmt.Fprintf(&b, "**Reason:** %s\n\n", t.Reason)
	}
	b.WriteString("Files:\n\n")
	for _, f := range files {
		_, _ = fmt.Fprintf(&b, "- `%s`\n", f)
	}
	b.WriteString("\n**Merging deletes the object.** `pr-claim-delete.yaml` checks that this deletes exactly this claim " +
		"and nothing else. Once it is merged, `delete-claim-xr.yaml` waits for Flux to apply the revision and then " +
		"deletes the object on the management cluster.\n")
	_, _ = fmt.Fprintf(&b, "\nOrder ID: `%s`\n\n---\n*Opened by machinery-order-service (teardown)*\n", o.Name)
	return Convention{
		Branch: "delete-claim/" + x.Name,
		Title:  fmt.Sprintf("Delete claim: %s/%s", x.Kind, x.Name),
		Body:   b.String(),
	}
}

// AdoptConventionFor is the pull request that hands a hand-written XR to
// the order (docs/adr/0004-recover-adopt.md): branch adopt/<xr>, the file
// with only the order-id label and annotation, the template, adopted-by
// and (if missing) owner annotations added.
func AdoptConventionFor(o *v1alpha1.Order, xr *v1alpha1.ObjectRef) Convention {
	a := o.Spec.Adopted
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Hands the hand-written `%s` `%s` to machinery-order-service as order `%s`.\n\n", xr.Kind, xr.Name, o.Name)
	_, _ = fmt.Fprintf(&b, "The only change to `%s`:\n\n", a.Path)
	_, _ = fmt.Fprintf(&b, "- label and annotation `%s: %s`\n", v1alpha1.OrderIDKey, o.Name)
	_, _ = fmt.Fprintf(&b, "- annotation `%s: %s`\n\n", v1alpha1.TemplateKey, o.Spec.Template)
	b.WriteString("**Merging changes nothing on the cluster** but the XR's label and annotations. From then on the order " +
		"follows the XR (`claims orders get`), and it can be torn down through the service like any order.\n")
	if a.By != "" {
		_, _ = fmt.Fprintf(&b, "\nAdopted by `%s`.", a.By)
	}
	if o.Spec.Reason != "" {
		b.WriteString("\n\nReason: " + o.Spec.Reason)
	}
	_, _ = fmt.Fprintf(&b, "\n\nOrder ID: `%s`\n\n---\n*Opened by machinery-order-service (adopt)*\n", o.Name)
	return Convention{
		Branch: "adopt/" + xr.Name,
		Title:  fmt.Sprintf("chore(machinery): adopt %s %s as order %s", xr.Kind, xr.Name, o.Name),
		Body:   b.String(),
	}
}

// ChangeLabel is the label of a change-claim pull request, as the fleet
// repo's dispatch-change-claim.yaml sets it.
const ChangeLabel = "change-claim"

// ChangeConventionFor is the change-claim pull request of o's change
// (docs/adr/0009-change-an-order.md). The branch prefix change-claim/ is
// what the fleet repo's pr-claim-change.yaml gates (claim-change.py
// verify-pr: one claim file, only the allowed paths); title and label
// follow dispatch-change-claim.yaml. changes are "param: old -> new" lines.
func ChangeConventionFor(o *v1alpha1.Order, files, changes []string) Convention {
	x := o.Status.XRRef
	ns := x.Namespace
	if ns == "" {
		ns = "default"
	}
	c := o.Spec.Change
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Changes order `%s`:\n\n", o.Name)
	b.WriteString("| | |\n|---|---|\n")
	_, _ = fmt.Fprintf(&b, "| Kind | `%s` |\n| Name | `%s/%s` |\n", x.Kind, ns, x.Name)
	if d := o.Status.Delivery; d != nil && d.PullRequest != nil {
		_, _ = fmt.Fprintf(&b, "| Ordered in | %s |\n", d.PullRequest.URL)
	}
	if o.Spec.RequestedBy != "" {
		_, _ = fmt.Fprintf(&b, "| Ordered by | `%s` |\n", o.Spec.RequestedBy)
	}
	if c != nil && c.RequestedBy != "" {
		_, _ = fmt.Fprintf(&b, "| Requested by | `%s` |\n", c.RequestedBy)
	}
	if c != nil {
		_, _ = fmt.Fprintf(&b, "| Change | %d |\n", c.Attempt)
	}
	b.WriteString("\n")
	if c != nil && c.Reason != "" {
		_, _ = fmt.Fprintf(&b, "**Reason:** %s\n\n", c.Reason)
	}
	b.WriteString("Parameters:\n\n")
	for _, ch := range changes {
		_, _ = fmt.Fprintf(&b, "- %s\n", ch)
	}
	b.WriteString("\nFiles:\n\n")
	for _, f := range files {
		_, _ = fmt.Fprintf(&b, "- `%s`\n", f)
	}
	b.WriteString("\n**Merging changes the object in place.** `pr-claim-change.yaml` checks that this changes only " +
		"what may change. Once it is merged, Flux applies the file and Crossplane reconciles the object.\n")
	_, _ = fmt.Fprintf(&b, "\nOrder ID: `%s`\n\n---\n*Opened by machinery-order-service (change)*\n", o.Name)
	return Convention{
		Branch: "change-claim/" + x.Name,
		Title:  fmt.Sprintf("Change claim: %s/%s (%s)", x.Kind, x.Name, strings.Join(changes, ", ")),
		Body:   b.String(),
	}
}
