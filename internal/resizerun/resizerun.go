// Package resizerun writes the one-shot run that applies a VM's new size in
// the guest (docs/adr/0009-change-an-order.md "The VM resize run"): a
// ScheduledRun resize-<xr>.yaml next to the claim, rendered from the fleet
// repo's hack/claim-change-run.yaml the way hack/claim-change.py
// render_run does, byte for byte, because the fleet repo's
// pr-claim-change.yaml (verify-pr) renders it again and refuses any other
// content. The template and the baseos collection are read from the fleet
// repo's base branch at the time of the change, so they cannot drift from
// what verify-pr renders; only the naming, the windows and the per-kind
// table below are ported (keep them in sync with claim-change.py).
package resizerun

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Europe/Berlin in a distroless image

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/layout"
)

// Files in the fleet repository.
const (
	TemplatePath = "hack/claim-change-run.yaml"
	ScriptPath   = "hack/claim-change.py"
)

const (
	// Prefix of a run file and of its object's name (RUN_PREFIX).
	Prefix = "resize-"
	// XRMax is the longest XR name with a run (RUN_XR_MAX): job and pod
	// names carry the ScheduledRun's tick suffix.
	XRMax = 40
	// Window is how long a now/at run keeps trying (RUN_WINDOW).
	Window = 24 * time.Hour
	// AtMaxAhead is how far ahead an at run may start (AT_MAX_AHEAD).
	AtMaxAhead = 30 * 24 * time.Hour
	// MgmtKey names the cluster the claim (and its run) goes to.
	MgmtKey = "stuttgart-things.com/management-cluster"
)

// Kind is what claim-change.py knows about a VM kind (VM_KINDS,
// VM_RESOURCE).
type Kind struct {
	// Resource is the XR's plural resource, for the run's kubectl.
	Resource string
	// MemKey is the spec.vm key holding memory.
	MemKey string
	// HostRestart: the guest needs a restart from the host to see added
	// CPU and memory (Proxmox); vSphere restarts the VM itself.
	HostRestart bool
}

// Kinds are the kinds with a resize run.
var Kinds = map[string]Kind{
	"NativeProxmoxVM": {Resource: "nativeproxmoxvms.resources.stuttgart-things.com", MemKey: "memory", HostRestart: true},
	"NativeVsphereVM": {Resource: "nativevspherevms.resources.stuttgart-things.com", MemKey: "ram"},
}

var (
	berlin = mustBerlin()
	// name is claim-deletion.py's NAME.
	name = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	// baseos is BASEOS_COLLECTION = ("..." "...") or = "...".
	baseos = regexp.MustCompile(`(?m)^BASEOS_COLLECTION\s*=\s*\(?((?:\s*"[^"\n]*")+)\s*\)?`)
	piece  = regexp.MustCompile(`"([^"\n]*)"`)
)

func mustBerlin() *time.Location {
	l, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	return l
}

// Berlin is Europe/Berlin, the zone of the evening window.
func Berlin() *time.Location { return berlin }

// InvalidError: the reboot mode or time cannot be used (400).
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// Plan decides the run's window when the change is asked for (window in
// claim-change.py): now = right away for 24h, evening = 19:00-22:00
// Europe/Berlin (today, or tomorrow once 22:00 passed), at = from at (to
// the minute) for 24h, at most 30 days ahead. An empty mode is evening, as
// dispatch-change-claim.yaml defaults to.
func Plan(mode string, at *time.Time, now time.Time) (*v1alpha1.ChangeRun, error) {
	if mode == "" {
		mode = v1alpha1.RebootEvening
	}
	now = now.UTC().Truncate(time.Second)
	if mode != v1alpha1.RebootAt && at != nil {
		return nil, &InvalidError{Msg: "rebootAt: only with reboot at"}
	}
	var nb, ex time.Time
	switch mode {
	case v1alpha1.RebootNone:
		return &v1alpha1.ChangeRun{Reboot: mode}, nil
	case v1alpha1.RebootNow:
		nb, ex = now, now.Add(Window)
	case v1alpha1.RebootEvening:
		l := now.In(berlin)
		y, m, d := l.Date()
		start := time.Date(y, m, d, 19, 0, 0, 0, berlin)
		end := time.Date(y, m, d, 22, 0, 0, 0, berlin)
		if !l.Before(end) {
			start = time.Date(y, m, d+1, 19, 0, 0, 0, berlin)
			end = time.Date(y, m, d+1, 22, 0, 0, 0, berlin)
		}
		nb, ex = start.UTC(), end.UTC()
	case v1alpha1.RebootAt:
		if at == nil {
			return nil, &InvalidError{Msg: "reboot at needs rebootAt"}
		}
		t := at.UTC().Truncate(time.Minute)
		if t.Before(now.Add(-5*time.Minute)) || t.After(now.Add(AtMaxAhead)) {
			return nil, &InvalidError{Msg: fmt.Sprintf("rebootAt %s is not between now and %d days ahead", ISO(t), int(AtMaxAhead.Hours()/24))}
		}
		nb, ex = t, t.Add(Window)
	default:
		return nil, &InvalidError{Msg: fmt.Sprintf("reboot %q is not one of now, evening, at, none", mode)}
	}
	return &v1alpha1.ChangeRun{Reboot: mode, NotBefore: mtime(nb), Expires: mtime(ex)}, nil
}

func mtime(t time.Time) *metav1.Time { v := metav1.NewTime(t); return &v }

// ISO is claim-change.py's iso(): UTC, seconds, Z.
func ISO(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// RunName is the run's file and object name for an XR, "" with the reason
// when the name is too long for one.
func RunName(xr string) (string, string) {
	if len(xr) > XRMax {
		return "", fmt.Sprintf("%s is longer than %d characters; no resize run for it", xr, XRMax)
	}
	return Prefix + xr, ""
}

// Path is where the run of the claim at source goes: next to it.
func Path(source, xr string) string {
	return path.Join(path.Dir(source), Prefix+xr+".yaml")
}

// BaseOSCollection reads BASEOS_COLLECTION from claim-change.py.
func BaseOSCollection(script string) (string, error) {
	m := baseos.FindStringSubmatch(script)
	if m == nil {
		return "", fmt.Errorf("%s has no BASEOS_COLLECTION", ScriptPath)
	}
	var b strings.Builder
	for _, p := range piece.FindAllStringSubmatch(m[1], -1) {
		b.WriteString(p[1])
	}
	if b.Len() == 0 {
		return "", fmt.Errorf("%s: BASEOS_COLLECTION is empty", ScriptPath)
	}
	return b.String(), nil
}

// VM is the size of a VM XR and the cluster it goes to.
type VM struct {
	Kind, Name, CPU, Mem, Disk, ManagementCluster string
}

// Size reads the XR of a claim file (the document naming its own file).
func Size(content string) (*VM, error) {
	docs, err := layout.SplitDocuments(content)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if d.Annotations[layout.AnnotationSourcePath] == "" {
			continue
		}
		k, ok := Kinds[d.Kind]
		if !ok {
			return nil, nil
		}
		var root yaml.Node
		if err := yaml.Unmarshal([]byte(d.Content), &root); err != nil {
			return nil, err
		}
		vm := lookup(&root, "spec", "vm")
		return &VM{
			Kind: d.Kind, Name: d.Name, ManagementCluster: d.Annotations[MgmtKey],
			CPU: scalar(vm, "cpu"), Mem: scalar(vm, k.MemKey), Disk: scalar(vm, "disk"),
		}, nil
	}
	return nil, nil
}

func lookup(n *yaml.Node, keys ...string) *yaml.Node {
	if n != nil && n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	for _, k := range keys {
		if n == nil || n.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == k {
				next = n.Content[i+1]
			}
		}
		n = next
	}
	return n
}

// scalar is the value as Python's str() of yaml.safe_load gives it for
// the plain strings and integers of a size; "None" when it is missing.
func scalar(m *yaml.Node, key string) string {
	v := lookup(m, key)
	if v == nil || v.Kind != yaml.ScalarNode || v.Tag == "!!null" {
		return "None"
	}
	if v.Tag == "!!int" {
		if i, err := strconv.ParseInt(v.Value, 0, 64); err == nil {
			return strconv.FormatInt(i, 10)
		}
	}
	return v.Value
}

// Resized reports whether a change from old to new changes the VM's size.
func Resized(old, new *VM) bool {
	return old != nil && new != nil && (old.CPU != new.CPU || old.Mem != new.Mem || old.Disk != new.Disk)
}

// Render fills the run template for vm, whose claim is at source, with the
// window of run (render_run in claim-change.py).
func Render(tmpl, collection string, vm *VM, source string, run *v1alpha1.ChangeRun) (string, error) {
	k, ok := Kinds[vm.Kind]
	if !ok {
		return "", fmt.Errorf("%s has no resize run", vm.Kind)
	}
	if run == nil || run.NotBefore == nil || run.Expires == nil {
		return "", fmt.Errorf("no run window")
	}
	if vm.ManagementCluster == "" || !name.MatchString(vm.ManagementCluster) {
		return "", fmt.Errorf("the claim has no valid %s annotation (%q)", MgmtKey, vm.ManagementCluster)
	}
	runName, why := RunName(vm.Name)
	if why != "" {
		return "", fmt.Errorf("%s", why)
	}
	nb, ex := run.NotBefore.UTC(), run.Expires.UTC()
	reboot, text := "none", "no restart, the vSphere provider restarts the VM itself"
	if k.HostRestart {
		reboot, text = "host", "restart from the Proxmox host so pending CPU and memory apply"
	}
	// The order of render_run's dict: replacement is sequential there too.
	values := [][2]string{
		{"KIND", vm.Kind},
		{"XR", vm.Name},
		{"MANAGEMENT_CLUSTER", vm.ManagementCluster},
		{"SOURCE", source},
		{"NAME", runName},
		{"RUN_SOURCE", Path(source, vm.Name)},
		{"NOT_BEFORE", ISO(nb)},
		{"EXPIRES", ISO(ex)},
		{"NOT_BEFORE_EPOCH", strconv.FormatInt(nb.Unix(), 10)},
		{"EXPIRES_EPOCH", strconv.FormatInt(ex.Unix(), 10)},
		{"XR_RESOURCE", k.Resource},
		{"CPU", vm.CPU},
		{"MEM_KEY", k.MemKey},
		{"MEM", vm.Mem},
		{"DISK", vm.Disk},
		{"RUN", runName + "-" + nb.Format("200601021504")},
		{"REBOOT", reboot},
		{"BASEOS_COLLECTION", collection},
		{"REBOOT_TEXT", text},
	}
	out := tmpl
	for _, kv := range values {
		out = strings.ReplaceAll(out, "@@"+kv[0]+"@@", kv[1])
	}
	if strings.Contains(out, "@@") {
		return "", fmt.Errorf("%s has a placeholder the service does not fill", path.Base(TemplatePath))
	}
	return out, nil
}

// Find is the claim file among files that holds a VM XR named xr.
func Find(files []v1alpha1.RenderedFile, xr string) (string, *VM) {
	for _, f := range files {
		if vm, err := Size(f.Content); err == nil && vm != nil && vm.Name == xr {
			return f.Path, vm
		}
	}
	return "", nil
}
