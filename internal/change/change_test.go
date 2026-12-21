package change_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/change"
	"github.com/stuttgart-things/machinery-order-service/internal/intake"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

// vm renders like xr-native-vm, with the size in spec.vm and the owner
// from the parameter, else from the login ("login" stands for the token).
func vm(extra string) func(map[string]any) string {
	return func(p map[string]any) string {
		s := func(k, def string) string {
			if v, ok := p[k].(string); ok && v != "" {
				return v
			}
			return def
		}
		return fmt.Sprintf(`apiVersion: resources.stuttgart-things.com/v1alpha1
kind: NativeVsphereVM
metadata:
  name: %[1]s
  labels:
    stuttgart-things.com/order-id: %[2]s
  annotations:
    stuttgart-things.com/source-path: %[3]s
    stuttgart-things.com/owner: %[4]s
spec:
  vm:
    name: %[1]s
    size: %[5]s
    cpu: %[6]s
%[7]s`, s("name", "demo"), s("order_id", ""), s("source_path", ""), s("owner", "user:default/login"),
			s("size", "medium"), map[string]string{"small": "2", "medium": "4", "large": "8"}[s("size", "medium")], extra)
	}
}

func setup(t *testing.T, extra string) (*rendertest.Fake, *v1alpha1.Order, *v1alpha1.ManagementCluster) {
	t.Helper()
	f := &rendertest.Fake{
		Identity:   map[string]string{"owner": "owner", "requested_by": "user"},
		Changeable: map[string]bool{"size": true},
	}
	f.AddTemplate("vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, vm(extra))
	mc := &v1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: "machinery"},
		Spec: v1alpha1.ManagementClusterSpec{GitOps: v1alpha1.GitOps{OrdersPath: "orders"}}}
	raw, _ := intake.Encode(map[string]any{"name": "web", "size": "medium", "owner": "group:default/team"})
	o := &v1alpha1.Order{ObjectMeta: metav1.ObjectMeta{Name: "ord-1"},
		Spec: v1alpha1.OrderSpec{Template: "vm", Parameters: raw, RequestedBy: "user:default/alice"}}
	rd, err := intake.Render(context.Background(), f, o, mc, "alice-token")
	if err != nil {
		t.Fatal(err)
	}
	o.Spec.Rendered = rd
	return f, o, mc
}

func TestMakeChangesOnlyTheParameter(t *testing.T) {
	f, o, mc := setup(t, "")
	before := o.Spec.Rendered.Files[0].Content
	p, err := change.Make(context.Background(), f, o, mc, "bob-token", map[string]any{"size": "large"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diffs) != 1 || p.Diffs[0].Old != "medium" || p.Diffs[0].New != "large" {
		t.Fatalf("diffs %+v", p.Diffs)
	}
	got := p.Rendered.Files[0].Content
	for _, want := range []string{"size: large", "cpu: \"8\"", "owner: group:default/team", "order-id: ord-1"} {
		if !strings.Contains(got, want) && !strings.Contains(got, strings.ReplaceAll(want, `"`, "")) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "login") {
		t.Errorf("the login's owner leaked into the file:\n%s", got)
	}
	if before == got {
		t.Error("file unchanged")
	}
	params, _ := intake.Decode(p.Rendered.Parameters)
	if params["size"] != "large" || params["owner"] != "group:default/team" || params["requested_by"] != "user:default/alice" || params["order_id"] != "ord-1" {
		t.Errorf("parameters %v", params)
	}
	// both renders without requested_by and owner, with the caller's token
	for _, rp := range f.Params[1:] {
		if _, ok := rp["owner"]; ok {
			t.Errorf("owner sent: %v", rp)
		}
		if _, ok := rp["requested_by"]; ok {
			t.Errorf("requested_by sent: %v", rp)
		}
	}
	for _, tok := range f.Tokens[1:] {
		if tok != "bob-token" {
			t.Errorf("token %q", tok)
		}
	}
}

func TestMakeRefuses(t *testing.T) {
	f, o, mc := setup(t, "")
	var inv *intake.InvalidError
	for name, changes := range map[string]map[string]any{
		"not changeable": {"name": "other"},
		"identity":       {"owner": "group:default/x"},
		"reserved":       {"order_id": "x"},
		"same value":     {"size": "medium"},
		"empty":          {},
	} {
		if _, err := change.Make(context.Background(), f, o, mc, "", changes); !errors.As(err, &inv) {
			t.Errorf("%s: want InvalidError, got %v", name, err)
		}
	}
}

func TestMakeConflictWhenGitDiffers(t *testing.T) {
	f, o, mc := setup(t, "")
	// someone resized the VM in git by hand
	o.Spec.Rendered.Files[0].Content = strings.Replace(o.Spec.Rendered.Files[0].Content, "cpu: 4", "cpu: 6", 1)
	var ce *change.ConflictError
	if _, err := change.Make(context.Background(), f, o, mc, "", map[string]any{"size": "large"}); !errors.As(err, &ce) {
		t.Fatalf("want ConflictError, got %v", err)
	}
}

func TestMakeKeepsUnrelatedTemplateChanges(t *testing.T) {
	f, o, mc := setup(t, "")
	// the template grew a field since the order: not written by the change
	f.AddTemplate("vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, vm("    disk: 64\n"))
	p, err := change.Make(context.Background(), f, o, mc, "", map[string]any{"size": "small"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Rendered.Files[0].Content; strings.Contains(got, "disk") || !strings.Contains(got, "size: small") {
		t.Errorf("got\n%s", got)
	}
}

func TestMakeUsesLatestRevision(t *testing.T) {
	f, o, mc := setup(t, "")
	p, err := change.Make(context.Background(), f, o, mc, "", map[string]any{"size": "large"})
	if err != nil {
		t.Fatal(err)
	}
	o.Spec.Revisions = []v1alpha1.Revision{{Attempt: 1, Rendered: *p.Rendered}}
	o.Status.Revision = 1
	p2, err := change.Make(context.Background(), f, o, mc, "", map[string]any{"size": "small"})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Diffs[0].Old != "large" || !strings.Contains(p2.Rendered.Files[0].Content, "size: small") {
		t.Errorf("diffs %+v\n%s", p2.Diffs, p2.Rendered.Files[0].Content)
	}
}

func TestMergeDocument(t *testing.T) {
	git := "a: 1\nb:\n  c: x # keep\n  d: [1, 2]\n"
	got, err := change.MergeDocument(git, "a: 1\nb:\n  c: x\n  d: [1, 2]\n", "a: 1\nb:\n  c: y\n  d: [1, 2]\n  e: new\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "c: y") || !strings.Contains(got, "e: new") || !strings.Contains(got, "# keep") {
		t.Errorf("got\n%s", got)
	}
	if _, err := change.MergeDocument("a: 2\n", "a: 1\n", "a: 3\n"); err == nil {
		t.Error("conflict not detected")
	}
	got, err = change.MergeDocument("a: 1\nb: 2\n", "a: 1\nb: 2\n", "a: 1\n")
	if err != nil || strings.Contains(got, "b:") {
		t.Errorf("removal: %v\n%s", err, got)
	}
}

// TestMakeNeverShrinksTheDisk: a smaller size keeps the disk git holds
// (verify-pr refuses a shrinking disk), and a later larger size grows it
// from there.
func TestMakeNeverShrinksTheDisk(t *testing.T) {
	f, o, mc := setup(t, "")
	disks := map[string]string{"small": "40", "medium": "64", "large": "100"}
	sized := func(p map[string]any) string {
		size, _ := p["size"].(string)
		if size == "" {
			size = "medium"
		}
		return vm("    disk: \"" + disks[size] + "\"\n")(p)
	}
	f.AddTemplate("vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, sized)
	rd, err := intake.Render(context.Background(), f, o, mc, "alice-token")
	if err != nil {
		t.Fatal(err)
	}
	o.Spec.Rendered = rd
	step := func(attempt int, size, wantCPU, wantDisk string) {
		t.Helper()
		p, err := change.Make(context.Background(), f, o, mc, "", map[string]any{"size": size})
		if err != nil {
			t.Fatalf("%s: %v", size, err)
		}
		got := p.Rendered.Files[0].Content
		if !strings.Contains(got, "cpu: \""+wantCPU+"\"") && !strings.Contains(got, "cpu: "+wantCPU+"\n") ||
			!strings.Contains(got, "disk: \""+wantDisk+"\"") {
			t.Fatalf("%s: want cpu %s disk %s in\n%s", size, wantCPU, wantDisk, got)
		}
		o.Spec.Revisions = append(o.Spec.Revisions, v1alpha1.Revision{Attempt: attempt, Rendered: *p.Rendered})
		o.Status.Revision = attempt
	}
	step(1, "small", "2", "64")  // down: the disk stays
	step(2, "medium", "4", "64") // back up to the disk it has: no conflict
	step(3, "small", "2", "64")  // down again
	step(4, "large", "8", "100") // up beyond: grows from git's 64
}

// TestMergeDocumentKeepsLayout: a value change edits its line only; the
// rest of the file keeps git's indentation and comments (#122).
func TestMergeDocumentKeepsLayout(t *testing.T) {
	git := "spec:\n  vm:\n    cpu: \"4\"  # size medium\n    disk: \"64\"\n  roles:\n  - a\n  - b\n"
	before := "spec:\n  vm:\n    cpu: \"4\"\n    disk: \"64\"\n  roles:\n    - a\n    - b\n"
	after := "spec:\n  vm:\n    cpu: \"8\"\n    disk: \"100\"\n  roles:\n    - a\n    - b\n"
	got, err := change.MergeDocument(git, before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := "spec:\n  vm:\n    cpu: \"8\"  # size medium\n    disk: \"100\"\n  roles:\n  - a\n  - b\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// a structural change still re-encodes
	got, err = change.MergeDocument(git, before, after+"  extra: 1\n")
	if err != nil || !strings.Contains(got, "extra: 1") {
		t.Errorf("structural: %v\n%s", err, got)
	}
}
