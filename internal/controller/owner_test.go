package controller_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/machinery"
)

// TestOwnerFromXR (#50): the live sync takes owner and adopted-by from the
// XR's annotations into the status, only from an XR whose order-id label is
// this order's; a removed annotation empties status.owner; each change of
// it is a note in the history, in the current phase.
func TestOwnerFromXR(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	const id = "ord-000000000050"
	vm := func(labels, ann map[string]string) {
		e.machinery.Set("NativeVsphereVM", "default", "own-vm", machinery.Resource{Ready: true, Labels: labels, Annotations: ann})
	}
	mine := map[string]string{v1alpha1.OrderIDKey: id}

	e.order(t, id, `{"name":"own"}`)
	e.wait(t, id, "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(e.git.Pulls()[0].Number)

	// A machinery before v1.20.0: no labels, no annotations. Ready, no owner.
	vm(nil, nil)
	o := e.wait(t, id, "Ready", phase(v1alpha1.PhaseReady))
	if o.Status.Owner != "" || api.Owner(o) != "" {
		t.Fatalf("owner without annotations: %q", o.Status.Owner)
	}
	readyAt := len(o.Status.History)

	// The XR carries this order's label and an owner: taken, with a note.
	vm(mine, map[string]string{v1alpha1.OrderIDKey: id, v1alpha1.OwnerKey: "group:default/team-a", v1alpha1.AdoptedByKey: "user:default/root"})
	o = e.wait(t, id, "owner taken", func(o *v1alpha1.Order) bool { return o.Status.Owner == "group:default/team-a" })
	if o.Status.AdoptedBy != "user:default/root" || api.Owner(o) != "group:default/team-a" {
		t.Errorf("status: owner %q adoptedBy %q, Owner() %q", o.Status.Owner, o.Status.AdoptedBy, api.Owner(o))
	}
	if n := len(o.Status.History); n != readyAt+1 {
		t.Fatalf("history after the owner: %+v", o.Status.History)
	}
	if h := o.Status.History[readyAt]; h.Phase != v1alpha1.PhaseReady || h.Message != "owner taken from the XR: group:default/team-a" {
		t.Errorf("note %+v", h)
	}

	// The annotation changes: status follows, one more note.
	vm(mine, map[string]string{v1alpha1.OrderIDKey: id, v1alpha1.OwnerKey: "group:default/team-b"})
	o = e.wait(t, id, "owner changed", func(o *v1alpha1.Order) bool { return o.Status.Owner == "group:default/team-b" })
	if o.Status.AdoptedBy != "" || len(o.Status.History) != readyAt+2 {
		t.Errorf("after the change: adoptedBy %q history %+v", o.Status.AdoptedBy, o.Status.History)
	}

	// An XR of the name labelled for another order, or without a label:
	// ignored, whatever owner it carries.
	for _, labels := range []map[string]string{{v1alpha1.OrderIDKey: "ord-ffffffffffff"}, nil} {
		since := time.Now().Add(time.Second) // ObservedAt has second precision
		vm(labels, map[string]string{v1alpha1.OwnerKey: "group:default/intruder"})
		// a live poll after the change: the XR was looked at again
		o = e.wait(t, id, "observed again", func(o *v1alpha1.Order) bool {
			return o.Status.Live != nil && o.Status.Live.ObservedAt != nil && !o.Status.Live.ObservedAt.Time.Before(since)
		})
		if o.Status.Owner != "group:default/team-b" || len(o.Status.History) != readyAt+2 {
			t.Fatalf("labels %v: owner %q history %d", labels, o.Status.Owner, len(o.Status.History))
		}
	}

	// The owner annotation is removed: status.owner empties, the group
	// loses the view (docs/adr/0001-order-visibility.md).
	vm(mine, map[string]string{v1alpha1.OrderIDKey: id})
	o = e.wait(t, id, "owner removed", func(o *v1alpha1.Order) bool { return o.Status.Owner == "" })
	if api.Owner(o) != "" || len(o.Status.History) != readyAt+3 ||
		!strings.HasPrefix(o.Status.History[readyAt+2].Message, "owner removed") {
		t.Errorf("after removal: Owner() %q history %+v", api.Owner(o), o.Status.History)
	}
}

// TestOwnerFromXRSpecWins (#50): with an owner parameter, a different owner
// on the XR lands in status.owner but never decides visibility.
func TestOwnerFromXRSpecWins(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	const id = "ord-000000000051"
	e.order(t, id, `{"name":"spec","owner":"group:default/spec-team"}`)
	e.wait(t, id, "PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(e.git.Pulls()[0].Number)
	e.machinery.Set("NativeVsphereVM", "default", "spec-vm", machinery.Resource{Ready: true,
		Labels:      map[string]string{v1alpha1.OrderIDKey: id},
		Annotations: map[string]string{v1alpha1.OwnerKey: "group:default/other-team"}})
	o := e.wait(t, id, "status.owner from the XR", func(o *v1alpha1.Order) bool { return o.Status.Owner == "group:default/other-team" })
	if got := api.Owner(o); got != "group:default/spec-team" {
		t.Errorf("Owner() = %q, want the owner parameter", got)
	}
}
