// Package change plans the change of an order
// (docs/adr/0009-change-an-order.md): it renders the order twice through
// claim-machinery-api, with the parameters as they are and with the
// changed ones, and applies only the difference between the two renders to
// the files that are in git (a three-way merge). So a render that differs
// from git for another reason (a newer template version, identity
// parameters filled from another login) changes nothing else, and a
// difference that touches a value git holds differently is refused.
package change

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/layout"
	"github.com/stuttgart-things/machinery-order-service/internal/resizerun"
)

// ConflictError: the change cannot be applied to what is in git (409).
type ConflictError struct{ Msg string }

func (e *ConflictError) Error() string { return e.Msg }

// Diff is one changed parameter, for the pull request body.
type Diff struct {
	Param string
	Old   any
	New   any
}

// Plan is the revision a change writes and the parameters it changes.
type Plan struct {
	Rendered *v1alpha1.Rendered
	Diffs    []Diff
}

// Parameters returns the parameters of the effective render without what
// the service and the login fill in: the reserved ones, requested_by and
// every parameter the template binds to the login (identity). A render with
// them left out is the same for whoever renders; the three-way merge keeps
// their values from git.
func baseParameters(rd *v1alpha1.Rendered, identity map[string]string) (map[string]any, error) {
	params := map[string]any{}
	if rd.Parameters != nil {
		p, err := intake.Decode(rd.Parameters)
		if err != nil {
			return nil, err
		}
		params = p
	}
	for _, k := range intake.Reserved {
		delete(params, k)
	}
	delete(params, intake.ParamRequestedBy)
	for k := range identity {
		delete(params, k)
	}
	return params, nil
}

// Make plans the change of o to the given parameters, rendered with the
// caller's token (callerToken; "" = the service's own). Errors are
// *intake.InvalidError (400: unknown or unchangeable parameter, nothing
// changes), *ConflictError (409) or what the renderer answered
// (intake.RenderStatus).
func Make(ctx context.Context, r intake.Renderer, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster, callerToken string, changes map[string]any) (*Plan, error) {
	eff := o.EffectiveRendered()
	if eff == nil || len(eff.Files) == 0 {
		return nil, &ConflictError{Msg: "the order has no rendered files to change"}
	}
	if len(changes) == 0 {
		return nil, &intake.InvalidError{Msg: "parameters: name at least one parameter to change"}
	}
	rr := intake.For(r, mc)
	tmpl, err := rr.Template(ctx, o.Spec.Template, callerToken)
	if err != nil {
		return nil, err
	}
	reserved := map[string]bool{intake.ParamRequestedBy: true}
	for _, k := range intake.Reserved {
		reserved[k] = true
	}
	var bad []string
	for k := range changes {
		if reserved[k] || tmpl.Identity[k] != "" || !tmpl.Changeable[k] {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		ok := make([]string, 0, len(tmpl.Changeable))
		for k := range tmpl.Changeable {
			ok = append(ok, k)
		}
		sort.Strings(ok)
		allowed := "none"
		if len(ok) > 0 {
			allowed = strings.Join(ok, ", ")
		}
		return nil, &intake.InvalidError{Msg: fmt.Sprintf("template %s: %s cannot be changed (changeable: %s)",
			o.Spec.Template, strings.Join(bad, ", "), allowed)}
	}

	base, err := baseParameters(eff, tmpl.Identity)
	if err != nil {
		return nil, err
	}
	effParams := map[string]any{}
	if eff.EffectiveParameters != nil {
		if effParams, err = intake.Decode(eff.EffectiveParameters); err != nil {
			return nil, err
		}
	}
	sent := map[string]any{}
	if eff.Parameters != nil {
		if sent, err = intake.Decode(eff.Parameters); err != nil {
			return nil, err
		}
	}
	var diffs []Diff
	next := map[string]any{}
	for k, v := range base {
		next[k] = v
	}
	keys := make([]string, 0, len(changes))
	for k := range changes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		old, ok := sent[k]
		if !ok {
			old, ok = effParams[k]
		}
		if !ok {
			old = tmpl.Defaults[k]
		}
		if reflect.DeepEqual(normalize(old), normalize(changes[k])) {
			continue
		}
		diffs = append(diffs, Diff{Param: k, Old: old, New: changes[k]})
		next[k] = changes[k]
	}
	if len(diffs) == 0 {
		return nil, &intake.InvalidError{Msg: "parameters: every value is what the order has already"}
	}

	before, err := renderWith(ctx, r, o, mc, callerToken, base)
	if err != nil {
		return nil, err
	}
	after, err := renderWith(ctx, r, o, mc, callerToken, next)
	if err != nil {
		return nil, err
	}
	files, changed, err := mergeFiles(eff.Files, before.Files, after.Files)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, &intake.InvalidError{Msg: "parameters: the change renders the same files; nothing to change"}
	}

	rd := &v1alpha1.Rendered{
		Files:         files,
		RenderedAt:    metav1.NewTime(time.Now().UTC().Truncate(time.Second)),
		Usage:         after.Usage,
		PlatformUsage: after.PlatformUsage,
	}
	// What the service sent and what was rendered with, as before, with the
	// changed values: owner, requested_by and the reserved parameters stay
	// as they are in git.
	for _, d := range diffs {
		sent[d.Param] = d.New
	}
	if rd.Parameters, err = intake.Encode(sent); err != nil {
		return nil, err
	}
	if eff.EffectiveParameters != nil {
		for _, d := range diffs {
			effParams[d.Param] = d.New
		}
		if rd.EffectiveParameters, err = intake.Encode(effParams); err != nil {
			return nil, err
		}
	}
	return &Plan{Rendered: rd, Diffs: diffs}, nil
}

// renderWith renders o with the given user parameters, as the intake
// would, but without requested_by: an order copy without RequestedBy adds
// none, and the identity parameters are left to the login.
func renderWith(ctx context.Context, r intake.Renderer, o *v1alpha1.Order, mc *v1alpha1.ManagementCluster, token string, params map[string]any) (*v1alpha1.Rendered, error) {
	cp := o.DeepCopy()
	cp.Spec.RequestedBy = ""
	raw, err := intake.Encode(params)
	if err != nil {
		return nil, err
	}
	cp.Spec.Parameters = raw
	return intake.Render(ctx, r, cp, mc, token)
}

// normalize makes JSON numbers and Go numbers comparable.
func normalize(v any) any {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float32:
		return float64(n)
	}
	return v
}

// mergeFiles applies the difference between before and after (two renders)
// to eff (git). Every file and document must be in all three.
func mergeFiles(eff, before, after []v1alpha1.RenderedFile) ([]v1alpha1.RenderedFile, bool, error) {
	index := func(fs []v1alpha1.RenderedFile) map[string]string {
		m := map[string]string{}
		for _, f := range fs {
			m[f.Path] = f.Content
		}
		return m
	}
	b, a := index(before), index(after)
	if len(b) != len(a) {
		return nil, false, &ConflictError{Msg: "the change adds or removes files; that is a new order"}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			return nil, false, &ConflictError{Msg: "the change adds or removes files; that is a new order"}
		}
	}
	e := index(eff)
	for p := range a {
		if _, ok := e[p]; !ok {
			return nil, false, &ConflictError{Msg: fmt.Sprintf("the render writes %s, which the order does not have; re-order instead", p)}
		}
	}
	changed := false
	out := make([]v1alpha1.RenderedFile, 0, len(eff))
	for _, f := range eff {
		bc, ok := b[f.Path]
		if !ok || bc == a[f.Path] {
			out = append(out, f)
			continue
		}
		content, err := mergeFile(f.Path, f.Content, bc, a[f.Path])
		if err != nil {
			return nil, false, err
		}
		if content != f.Content {
			changed = true
		}
		out = append(out, v1alpha1.RenderedFile{Path: f.Path, Content: content})
	}
	return out, changed, nil
}

func mergeFile(path, eff, before, after string) (string, error) {
	ed, err := layout.SplitDocuments(eff)
	if err != nil {
		return "", fmt.Errorf("%s in git: %w", path, err)
	}
	bd, err := layout.SplitDocuments(before)
	if err != nil {
		return "", err
	}
	ad, err := layout.SplitDocuments(after)
	if err != nil {
		return "", err
	}
	if len(ed) != len(bd) || len(bd) != len(ad) {
		return "", &ConflictError{Msg: fmt.Sprintf("%s: the change adds or removes documents; that is a new order", path)}
	}
	for i := range ed {
		if _, ok := resizerun.Kinds[ad[i].Kind]; ok {
			b, a, err := keepDisk(ed[i].Content, bd[i].Content, ad[i].Content)
			if err != nil {
				return "", fmt.Errorf("%s, %s %s: %w", path, ad[i].Kind, ad[i].Name, err)
			}
			bd[i].Content, ad[i].Content = b, a
		}
		if bd[i].Content == ad[i].Content {
			continue
		}
		merged, err := MergeDocument(ed[i].Content, bd[i].Content, ad[i].Content)
		if err != nil {
			return "", &ConflictError{Msg: fmt.Sprintf("%s, %s %s: %v", path, ed[i].Kind, ed[i].Name, err)}
		}
		ed[i].Content = merged
	}
	return layout.File{Path: path, Documents: ed}.Content(), nil
}

// keepDisk adjusts the two renders of a VM so that the change never
// shrinks its disk: neither provider can shrink a disk, and the fleet
// repo's verify-pr refuses it (claim-change.py set-size keeps the larger
// disk the same way). The disk in git (eff) counts, not the render of the
// current size: an earlier downsize may have kept a larger disk there.
// New size's disk at most git's: the disk is left as it is. Larger: it
// grows from what git holds.
func keepDisk(eff, before, after string) (string, string, error) {
	path := []step{{key: "spec"}, {key: "vm"}, {key: "disk"}}
	disk := func(doc string) (*yaml.Node, *yaml.Node, int, bool, error) {
		root, err := parse(doc)
		if err != nil {
			return nil, nil, 0, false, err
		}
		n, ok := lookup(root, path)
		if !ok || n.Kind != yaml.ScalarNode {
			return root, nil, 0, false, nil
		}
		v, err := strconv.Atoi(n.Value)
		return root, n, v, err == nil, nil
	}
	_, en, ev, eok, err := disk(eff)
	if err != nil {
		return "", "", err
	}
	b, bn, bv, bok, err := disk(before)
	if err != nil {
		return "", "", err
	}
	a, an, av, aok, err := disk(after)
	if err != nil {
		return "", "", err
	}
	if !eok || !bok || !aok || bv == ev && av >= bv {
		return before, after, nil
	}
	if av <= ev {
		if av == bv {
			return before, after, nil
		}
		an.Value, an.Tag, an.Style = bn.Value, bn.Tag, bn.Style
		out, err := encode(a)
		return before, out, err
	}
	bn.Value, bn.Tag, bn.Style = en.Value, en.Tag, en.Style
	out, err := encode(b)
	return out, after, err
}
