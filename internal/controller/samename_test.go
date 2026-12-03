package controller_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

// A VM and a bucket of the same name on the same ManagementCluster (#38):
// the XR kind is in the file name, so the bucket reaches PROpen although the
// VM is merged already. A VM
// whose old file <name>.yaml (before #38) holds the same XR is still
// refused; a bucket next to that old VM file is not.
func TestSameNameOtherKind(t *testing.T) {
	e := start(t)
	e.cluster(t, false)
	const dir = "orders/"
	mc := &v1alpha1.ManagementCluster{}
	if err := e.c.Get(context.Background(), client.ObjectKey{Name: "machinery"}, mc); err != nil {
		t.Fatal(err)
	}
	mc.Spec.GitOps.OrdersPath = "orders"
	if err := e.c.Update(context.Background(), mc); err != nil {
		t.Fatal(err)
	}
	e.renderer.AddTemplate("native-vm", &render.XRType{APIVersion: "resources.stuttgart-things.com/v1alpha1", Kind: "NativeVsphereVM"}, nil)
	e.renderer.AddTemplate("minio-bucket", &render.XRType{APIVersion: "storage.stuttgart-things.com/v1alpha1", Kind: "MinioBucket"}, func(p map[string]any) string {
		return fmt.Sprintf("---\napiVersion: storage.stuttgart-things.com/v1alpha1\nkind: MinioBucket\nmetadata:\n  name: %[1]s\n  labels:\n    stuttgart-things.com/order-id: %[2]s\n  annotations:\n    stuttgart-things.com/source-path: %[3]s\n    stuttgart-things.com/order-id: %[2]s\n",
			p["name"], p["order_id"], p["source_path"])
	})
	create := func(id, template, name string) {
		t.Helper()
		o := &v1alpha1.Order{
			ObjectMeta: metav1.ObjectMeta{Name: id, Namespace: "default"},
			Spec: v1alpha1.OrderSpec{Template: template, Parameters: &runtime.RawExtension{Raw: []byte(`{"name":"` + name + `"}`)},
				Placement: v1alpha1.Placement{ManagementCluster: "machinery"}},
		}
		if err := e.c.Create(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}

	// foo: the VM is merged, then a bucket foo: PROpen with its own file
	create("ord-00000000038a", "native-vm", "foo")
	vm := e.wait(t, "ord-00000000038a", "VM PROpen", phase(v1alpha1.PhasePROpen))
	e.git.Merge(e.git.Pulls()[0].Number)
	e.wait(t, "ord-00000000038a", "VM Merged", phase(v1alpha1.PhaseMerged))
	create("ord-00000000038b", "minio-bucket", "foo")
	b := e.wait(t, "ord-00000000038b", "bucket PROpen", phase(v1alpha1.PhasePROpen))
	if vm.Status.Files[0] != dir+"foo-nativevspherevm.yaml" || b.Status.Files[0] != dir+"foo-miniobucket.yaml" {
		t.Errorf("files: vm %v bucket %v", vm.Status.Files, b.Status.Files)
	}
	if xr, ok := e.git.File("claim-minio-bucket-foo", dir+"foo-miniobucket.yaml"); !ok || !strings.Contains(xr, "kind: MinioBucket") {
		t.Errorf("bucket file on its branch:\n%s", xr)
	}

	// bar: main has the VM bar under the old name bar.yaml
	old := "---\napiVersion: resources.stuttgart-things.com/v1alpha1\nkind: NativeVsphereVM\nmetadata:\n  name: bar-vm\n  annotations:\n    stuttgart-things.com/source-path: " + dir + "bar.yaml\n"
	e.git.Commit("main", "an order from before #38", map[string]*string{dir + "bar.yaml": &old})
	create("ord-00000000038c", "native-vm", "bar")
	o := e.wait(t, "ord-00000000038c", "second VM bar Failed", phase(v1alpha1.PhaseFailed))
	if !strings.Contains(o.Status.Message, "bar.yaml exists already on main with the NativeVsphereVM bar-vm") {
		t.Errorf("message %q", o.Status.Message)
	}
	create("ord-00000000038d", "minio-bucket", "bar")
	e.wait(t, "ord-00000000038d", "bucket bar PROpen", phase(v1alpha1.PhasePROpen))
}
