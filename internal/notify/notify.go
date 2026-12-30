// Package notify tells people about their orders (#72): one homerun2
// message per phase change that needs them (PR open, Ready, Failed,
// Cancelled, teardown PR open, Deleted), per approval event (awaiting
// approval, approved, rejected; docs/adr/0007-approval.md) and per lifetime
// event (expiry warning, extension, reminder; #30), pitched to a homerun2
// omni-pitcher. Delivery
// to a person (mail, inbox) is homerun2's catchers' and #73's business.
//
// Sending is best effort, as in claim-machinery-api: a message that cannot
// be pitched is logged and not retried, and it never holds up an order.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
)

// System is the homerun2 system of every message.
const System = "machinery-order-service"

// Message is a homerun2 omni-pitcher /pitch message (the fields
// claim-machinery-api's internal/notify sends).
type Message struct {
	Title           string `json:"title"`
	Message         string `json:"message"`
	Severity        string `json:"severity,omitempty"`
	Author          string `json:"author,omitempty"`
	Timestamp       string `json:"timestamp,omitempty"`
	System          string `json:"system,omitempty"`
	Tags            string `json:"tags,omitempty"`
	AssigneeAddress string `json:"assigneeaddress,omitempty"`
	AssigneeName    string `json:"assigneename,omitempty"`
	Artifacts       string `json:"artifacts,omitempty"`
	URL             string `json:"url,omitempty"`

	// Seq is the index of the timeline entry the message is about (not
	// pitched; the inbox names its Message after it, #73).
	Seq int `json:"-"`
	// Phase is that entry's phase (not pitched).
	Phase v1alpha1.Phase `json:"-"`
	// Event is that entry's event, "" for a phase change (not pitched).
	Event string `json:"-"`
}

// Target is an omni-pitcher: its base URL (/pitch is appended) and bearer
// token.
type Target struct {
	URL   string
	Token string
}

// Sender pitches a message to a target.
type Sender interface {
	Send(ctx context.Context, t Target, m Message) error
}

// HTTP is the Sender for a real omni-pitcher.
type HTTP struct {
	// Client defaults to one with a 10s timeout.
	Client *http.Client
}

// Send posts m to t's /pitch.
func (h HTTP) Send(ctx context.Context, t Target, m Message) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.URL, "/")+"/pitch", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if t.Token != "" {
		req.Header.Set("Authorization", "Bearer "+t.Token)
	}
	c := h.Client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("omni-pitcher answered %s", resp.Status)
	}
	return nil
}

// Recipient is who a message about o is for: the owner (user:… or
// group:…), else the orderer.
func Recipient(o *v1alpha1.Order) string {
	if owner := o.OwnerParameter(); owner != "" {
		return owner
	}
	if o.Status.Owner != "" {
		return o.Status.Owner
	}
	return o.Spec.RequestedBy
}

// Messages are the messages for the timeline entries of o from index from
// on (the phases one status update added). uiURL is the service's external
// URL with its base path; "" leaves the order link out.
func Messages(o *v1alpha1.Order, from int, uiURL string) []Message {
	if from < 0 {
		from = 0
	}
	var out []Message
	for i := min(from, len(o.Status.History)); i < len(o.Status.History); i++ {
		h := o.Status.History[i]
		if IsNote(o.Status.History, i) {
			continue
		}
		if m, ok := message(o, h, uiURL); ok {
			m.Seq, m.Phase, m.Event = i, h.Phase, h.Event
			out = append(out, m)
		}
	}
	return out
}

// IsNote reports whether timeline entry i is a note within its phase (an
// unverified capability, a new owner; #98) rather than a phase change or an
// event: SetPhase never records the same phase twice in a row, so an entry
// without an event that repeats the previous entry's phase is a note. The
// UI's timeline reads it the same way. Notes are not announced.
func IsNote(history []v1alpha1.PhaseTransition, i int) bool {
	return i > 0 && i < len(history) && history[i].Event == "" && history[i].Phase == history[i-1].Phase
}

// Rebuilt reports whether o's status was rebuilt from git instead of
// followed from the order on: recovered (spec.recovered, #4823) or restored
// from a backup without its status (#100; the controller then records phase
// Recovered). Its pull request and Ready were announced before, so they are
// not announced again.
func Rebuilt(o *v1alpha1.Order) bool {
	if o.Spec.Recovered != nil {
		return true
	}
	for _, h := range o.Status.History {
		if h.Phase == v1alpha1.PhaseRecovered {
			return true
		}
	}
	return false
}

func message(o *v1alpha1.Order, h v1alpha1.PhaseTransition, uiURL string) (Message, bool) {
	link := ""
	if uiURL != "" {
		link = strings.TrimRight(uiURL, "/") + "/ui/orders/" + o.Name
	}
	m := Message{
		System:       System,
		Author:       System,
		Timestamp:    h.Time.UTC().Format(time.RFC3339),
		AssigneeName: Recipient(o),
		URL:          link,
	}
	what := subject(o)
	if h.Event != "" {
		return eventMessage(o, h, m, what)
	}
	switch h.Phase {
	case v1alpha1.PhasePROpen:
		if Rebuilt(o) {
			// rebuilt from git: the PR was announced when it was opened
			return m, false
		}
		m.Severity = "info"
		m.Title = fmt.Sprintf("Order %s: pull request open", o.Name)
		pr := prOf(o.Status.Delivery)
		if pr != nil {
			m.URL = pr.URL
		}
		m.Message = fmt.Sprintf("%s waits for its pull request%s.", what, prText(pr, o.Spec.AutoMerge != nil))
	case v1alpha1.PhaseReady:
		if Rebuilt(o) {
			// it was Ready before the Order was rebuilt
			return m, false
		}
		m.Severity = "success"
		m.Title = fmt.Sprintf("Order %s is Ready", o.Name)
		m.Message = what + " is Ready"
		if mc := cluster(o); mc != "" {
			m.Message += " on " + mc
		}
		m.Message += "."
		if u := o.Status.Usage; u != nil && u.Text != "" {
			m.Message += "\n\n" + u.Text
		} else if l := o.Status.Live; l != nil && l.Address != "" {
			m.Message += " Address: " + l.Address + "."
		}
	case v1alpha1.PhaseFailed:
		m.Severity = "error"
		m.Title = fmt.Sprintf("Order %s failed", o.Name)
		m.Message = fmt.Sprintf("%s failed: %s", what, h.Message)
	case v1alpha1.PhaseTeardownPROpen:
		m.Severity = "info"
		m.Title = fmt.Sprintf("Order %s: teardown pull request open", o.Name)
		var pr *v1alpha1.PullRequest
		if o.Status.Teardown != nil {
			pr = prOf(o.Status.Teardown.Delivery)
		}
		if pr != nil {
			m.URL = pr.URL
		}
		auto := o.Spec.Teardown != nil && o.Spec.Teardown.AutoMerge != nil
		m.Message = fmt.Sprintf("The teardown of %s waits for its pull request%s.", what, prText(pr, auto))
	case v1alpha1.PhaseChangePROpen:
		m.Severity = "info"
		m.Title = fmt.Sprintf("Order %s: change pull request open", o.Name)
		pr := changePR(o)
		if pr != nil {
			m.URL = pr.URL
		}
		auto := o.Spec.Change != nil && o.Spec.Change.AutoMerge != nil
		m.Message = fmt.Sprintf("The change of %s waits for its pull request%s.", what, prText(pr, auto))
	case v1alpha1.PhaseCancelled:
		// a rejection is its own event (EventRejected); this is a cancel or
		// a pull request closed without a merge (#113)
		m.Severity = "info"
		m.Title = fmt.Sprintf("Order %s cancelled", o.Name)
		// h.Message says why: "cancelled: pull request closed", "pull
		// request closed without a merge", ...
		m.Message = what + " was cancelled."
		if h.Message != "" {
			m.Message = fmt.Sprintf("%s: %s.", what, h.Message)
		}
		m.Message += " Nothing was built."
		if pr := prOf(o.Status.Delivery); pr != nil {
			m.URL = pr.URL
		}
	case v1alpha1.PhaseDeleted:
		m.Severity = "info"
		m.Title = fmt.Sprintf("Order %s: deleted", o.Name)
		m.Message = h.Message
		if m.Message == "" {
			m.Message = what + " is deleted."
		}
	default:
		return m, false
	}
	m.Tags = tags(o, h.Phase)
	return m, true
}

// eventMessage is the message of an approval event
// (docs/adr/0007-approval.md). Its tags carry "approval", so a catcher can
// route "awaiting approval" to the approvers.
func eventMessage(o *v1alpha1.Order, h v1alpha1.PhaseTransition, m Message, what string) (Message, bool) {
	pr := prOf(o.Status.Delivery)
	switch h.Event {
	case v1alpha1.EventAwaitingApproval:
		m.Severity = "warning"
		m.Title = fmt.Sprintf("Order %s waits for approval", o.Name)
		m.Message = fmt.Sprintf("%s waits for approval%s: approve or reject it in machinery-order-service, or merge or close the pull request.",
			what, prRef(pr))
	case v1alpha1.EventApproved:
		m.Severity = "success"
		m.Title = fmt.Sprintf("Order %s approved", o.Name)
		m.Message = fmt.Sprintf("%s was %s. The service merges its pull request%s once its checks pass.", what, h.Message, prRef(pr))
	case v1alpha1.EventRejected:
		m.Severity = "error"
		m.Title = fmt.Sprintf("Order %s rejected", o.Name)
		m.Message = fmt.Sprintf("%s was %s.", what, h.Message)
	case v1alpha1.EventTeardownAwaitingApproval:
		pr = teardownPR(o)
		m.Severity = "warning"
		m.Title = fmt.Sprintf("Teardown of order %s waits for approval", o.Name)
		m.Message = fmt.Sprintf("The teardown of %s waits for approval%s: approve or reject it in machinery-order-service, or merge or close the pull request. Approving deletes it.",
			what, prRef(pr))
	case v1alpha1.EventTeardownApproved:
		pr = teardownPR(o)
		m.Severity = "success"
		m.Title = fmt.Sprintf("Teardown of order %s approved", o.Name)
		m.Message = fmt.Sprintf("%s: %s. The service merges the teardown pull request%s once its checks pass, then it is deleted.", what, h.Message, prRef(pr))
	case v1alpha1.EventTeardownRejected:
		pr = teardownPR(o)
		// a decision, not a failure: what the order built stays
		m.Severity = "info"
		m.Title = fmt.Sprintf("Teardown of order %s rejected", o.Name)
		m.Message = fmt.Sprintf("%s: %s. It stays.", what, h.Message)
	case v1alpha1.EventChangeAwaitingApproval, v1alpha1.EventChangeApproved, v1alpha1.EventChangeRejected,
		v1alpha1.EventChanged, v1alpha1.EventChangeWithdrawn:
		return changeMessage(o, h, m, what)
	case v1alpha1.EventExpiryWarning, v1alpha1.EventExtended, v1alpha1.EventExpiryReminder:
		return lifetimeMessage(o, h, m, what)
	case v1alpha1.EventWaitingForCapacity, v1alpha1.EventCapacityAvailable:
		return capacityMessage(o, h, m, what)
	default:
		return m, false
	}
	if pr != nil && m.URL == "" {
		m.URL = pr.URL
	}
	m.Tags = tags(o, h.Phase) + ",approval," + strings.ToLower(h.Event)
	return m, true
}

// lifetimeMessage is the message of a lifetime event (#30,
// docs/adr/0008-order-lifetime.md); its tags carry "lifetime". The
// withdrawal of an expiry teardown after an extension is not announced:
// the extension was.
func lifetimeMessage(o *v1alpha1.Order, h v1alpha1.PhaseTransition, m Message, what string) (Message, bool) {
	switch h.Event {
	case v1alpha1.EventExpiryWarning:
		m.Severity = "warning"
		m.Title = fmt.Sprintf("Order %s expires soon", o.Name)
		m.Message = fmt.Sprintf("%s %s.", what, h.Message)
	case v1alpha1.EventExtended:
		m.Severity = "info"
		m.Title = fmt.Sprintf("Order %s extended", o.Name)
		m.Message = fmt.Sprintf("%s: %s.", what, h.Message)
	case v1alpha1.EventExpiryReminder:
		m.Severity = "warning"
		m.Title = fmt.Sprintf("Order %s expired, its teardown waits", o.Name)
		m.Message = fmt.Sprintf("%s %s.", what, h.Message)
		if pr := teardownPR(o); pr != nil && m.URL == "" {
			m.URL = pr.URL
		}
	}
	m.Tags = tags(o, h.Phase) + ",lifetime," + strings.ToLower(h.Event)
	return m, true
}

// capacityMessage is the message of a capacity event
// (docs/adr/0010-wait-for-capacity.md); its tags carry "capacity".
func capacityMessage(o *v1alpha1.Order, h v1alpha1.PhaseTransition, m Message, what string) (Message, bool) {
	m.Severity = "info"
	switch h.Event {
	case v1alpha1.EventWaitingForCapacity:
		m.Title = fmt.Sprintf("Order %s waits for capacity", o.Name)
		m.Message = fmt.Sprintf("%s is %s. It goes on by itself once it fits; you can cancel it until then.", what, h.Message)
		if c := o.Status.Capacity; c != nil && c.Deadline != nil {
			m.Message += fmt.Sprintf(" Without capacity by %s it is cancelled.", c.Deadline.UTC().Format(time.RFC3339))
		}
	case v1alpha1.EventCapacityAvailable:
		m.Title = fmt.Sprintf("Order %s goes on", o.Name)
		m.Message = fmt.Sprintf("%s: %s.", what, h.Message)
	}
	m.Tags = tags(o, h.Phase) + ",capacity," + strings.ToLower(h.Event)
	return m, true
}

// changeMessage is the message of a change event (#67,
// docs/adr/0009-change-an-order.md). Its tags carry "change"; the approval
// events also carry "approval", like those of an order or a teardown.
func changeMessage(o *v1alpha1.Order, h v1alpha1.PhaseTransition, m Message, what string) (Message, bool) {
	pr := changePR(o)
	tag := ",change,"
	switch h.Event {
	case v1alpha1.EventChangeAwaitingApproval:
		m.Severity = "warning"
		m.Title = fmt.Sprintf("Change of order %s waits for approval", o.Name)
		m.Message = fmt.Sprintf("The change of %s waits for approval%s: approve or reject it in machinery-order-service, or merge or close the pull request.",
			what, prRef(pr))
		tag = ",change,approval,"
	case v1alpha1.EventChangeApproved:
		m.Severity = "success"
		m.Title = fmt.Sprintf("Change of order %s approved", o.Name)
		m.Message = fmt.Sprintf("%s: %s. The service merges the change pull request%s once its checks pass, then Flux applies it.", what, h.Message, prRef(pr))
		tag = ",change,approval,"
	case v1alpha1.EventChangeRejected:
		// a decision, not a failure: the order stays as it was
		m.Severity = "info"
		m.Title = fmt.Sprintf("Change of order %s rejected", o.Name)
		m.Message = fmt.Sprintf("%s: %s. It stays as it was.", what, h.Message)
		tag = ",change,approval,"
	case v1alpha1.EventChangeWithdrawn:
		m.Severity = "info"
		m.Title = fmt.Sprintf("Change of order %s withdrawn", o.Name)
		m.Message = fmt.Sprintf("%s: %s. It stays as it was.", what, h.Message)
	case v1alpha1.EventChanged:
		m.Severity = "success"
		m.Title = fmt.Sprintf("Order %s changed", o.Name)
		m.Message = fmt.Sprintf("%s is changed and Ready again.", what)
		if u := o.Status.Usage; u != nil && u.Text != "" {
			m.Message += "\n\n" + u.Text
		}
	}
	if pr != nil && m.URL == "" {
		m.URL = pr.URL
	}
	m.Tags = tags(o, h.Phase) + tag + strings.ToLower(h.Event)
	return m, true
}

// changePR is the pull request of o's current change, or nil.
func changePR(o *v1alpha1.Order) *v1alpha1.PullRequest {
	if o.Status.Change == nil {
		return nil
	}
	return prOf(o.Status.Change.Delivery)
}

// teardownPR is the pull request of o's current teardown, or nil.
func teardownPR(o *v1alpha1.Order) *v1alpha1.PullRequest {
	if o.Status.Teardown == nil {
		return nil
	}
	return prOf(o.Status.Teardown.Delivery)
}

func prRef(pr *v1alpha1.PullRequest) string {
	if pr == nil {
		return ""
	}
	return fmt.Sprintf(" #%d (%s)", pr.Number, pr.URL)
}

func subject(o *v1alpha1.Order) string {
	if x := o.Status.XRRef; x != nil && x.Kind != "" {
		return fmt.Sprintf("%s %s (order %s)", x.Kind, x.Name, o.Name)
	}
	return "Order " + o.Name
}

func cluster(o *v1alpha1.Order) string {
	if p := o.Status.Placement; p != nil && p.ManagementCluster != "" {
		return p.ManagementCluster
	}
	return o.Spec.Placement.ManagementCluster
}

func prOf(d *v1alpha1.DeliveryStatus) *v1alpha1.PullRequest {
	if d == nil {
		return nil
	}
	return d.PullRequest
}

func prText(pr *v1alpha1.PullRequest, autoMerge bool) string {
	s := ""
	if pr != nil {
		s = fmt.Sprintf(" #%d (%s)", pr.Number, pr.URL)
	}
	if autoMerge {
		return s + ": the service merges it once its checks pass"
	}
	return s + ": please review and merge it"
}

func tags(o *v1alpha1.Order, p v1alpha1.Phase) string {
	t := []string{"order", strings.ToLower(string(p))}
	if mc := cluster(o); mc != "" {
		t = append(t, mc)
	}
	if x := o.Status.XRRef; x != nil && x.Kind != "" {
		t = append(t, x.Kind)
	}
	// key=value like homerun2-git-pitcher's tags: a catcher reads it as
	// {tag:order}, e.g. homerun2-backstage-catcher's link to the order's
	// page in Backstage (sthings-backstage#330)
	t = append(t, "order="+o.Name)
	return strings.Join(t, ",")
}
