package web

import "html/template"

// pageHead is clusterbook's (internal/portal.go): the base URL, the embedded
// class before the first paint, and the design tokens. The copy under
// :where(:root) keeps the standalone look; the portal's :root wins.
const pageHead = `<base href="{{.Page.Base}}/">
    <script>if (window.self !== window.top) document.documentElement.classList.add('hr-embedded')</script>
    <style>
        :where(:root) {
            --hr-bg: #0f172a; --hr-surface: #111827; --hr-card: #1e293b; --hr-border: #334155;
            --hr-text: #e2e8f0; --hr-muted: #94a3b8; --hr-accent: #6366f1;
            --hr-font: -apple-system, BlinkMacSystemFont, 'Segoe UI', system-ui, sans-serif;
        }
        .embedded-bar { display: none; }
        .hr-embedded .banner { display: none; }
        .hr-embedded .embedded-bar { display: flex; align-items: center; justify-content: space-between; gap: 1rem; min-height: 44px; padding: 6px 16px; font-family: var(--hr-font); background: var(--hr-surface); border-bottom: 1px solid var(--hr-border); }
        .hr-embedded .container { padding-top: 1rem; }
        .embedded-sub { font-size: 13px; color: var(--hr-muted); }
    </style>
    {{if .Page.PortalTheme}}<link rel="stylesheet" href="/static/homerun2-tokens.css">{{end}}`

const styles = `<style>
        * { box-sizing: border-box; margin: 0; padding: 0; }
        body { font-family: var(--hr-font); background: var(--hr-bg); color: var(--hr-text); min-height: 100vh; }
        .container { max-width: 1200px; margin: 0 auto; padding: 2rem 1rem; }
        h1 { font-size: 1.75rem; margin-bottom: 0.25rem; }
        h2 { font-size: 1.1rem; margin: 1.5rem 0 0.75rem; color: var(--hr-muted); text-transform: uppercase; letter-spacing: 0.05em; }
        .subtitle { color: var(--hr-muted); margin-bottom: 1.5rem; }
        a { color: var(--hr-accent); text-decoration: none; }
        table { width: 100%; border-collapse: collapse; background: var(--hr-card); border-radius: 12px; overflow: hidden; }
        th { background: var(--hr-border); text-align: left; padding: 0.6rem 1rem; font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.05em; color: var(--hr-muted); }
        td { padding: 0.6rem 1rem; border-bottom: 1px solid var(--hr-border); font-size: 0.9rem; }
        code, pre { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.8rem; }
        .pill { display: inline-block; padding: 0.1rem 0.6rem; border-radius: 9999px; font-size: 0.75rem; border: 1px solid var(--hr-border); }
        .pill.ok { color: #22c55e; border-color: #22c55e; } .pill.bad { color: #ef4444; border-color: #ef4444; }
        .pill.busy { color: var(--hr-accent); border-color: var(--hr-accent); } .pill.muted { color: var(--hr-muted); }
        .card { background: var(--hr-card); border: 1px solid var(--hr-border); border-radius: 12px; padding: 1.25rem; margin-bottom: 1rem; }
        .grid { display: grid; grid-template-columns: max-content 1fr; gap: 0.4rem 1.5rem; font-size: 0.9rem; }
        .grid dt { color: var(--hr-muted); }
        .timeline { list-style: none; display: flex; flex-wrap: wrap; gap: 0.5rem; }
        .timeline li { padding: 0.5rem 0.75rem; border-radius: 8px; border: 1px solid var(--hr-border); font-size: 0.8rem; min-width: 7rem; }
        .timeline li.done, .timeline li.skipped { border-color: #22c55e; } .timeline li.current { border-color: var(--hr-accent); background: var(--hr-surface); }
        .timeline li.todo { opacity: 0.5; } .timeline small { display: block; color: var(--hr-muted); }
        details { margin-bottom: 0.5rem; } summary { cursor: pointer; padding: 0.4rem 0; }
        pre.usage { white-space: pre-wrap; }
        .usage h3 { display: inline; font-size: 1rem; margin: 0; }
        .usage h4 { font-size: 0.9rem; margin: 1rem 0 0.25rem; color: var(--hr-muted); } .usage h4:first-of-type { margin-top: 0; }
        .usage summary { padding: 0; } .usage[open] summary { margin-bottom: 0.75rem; }
        div.usage h3 { display: block; margin-bottom: 0.75rem; }
        .usage p, .usage ul, .usage ol { margin: 0.5rem 0; line-height: 1.5; } .usage ul, .usage ol { padding-left: 1.4rem; }
        .usage code { background: var(--hr-bg); border: 1px solid var(--hr-border); border-radius: 4px; padding: 0 0.25rem; overflow-wrap: anywhere; }
        .usage pre code { background: none; border: 0; padding: 0; }
        .usage a { overflow-wrap: anywhere; } .usage a:hover { text-decoration: underline; }
        pre { background: var(--hr-bg); border: 1px solid var(--hr-border); border-radius: 8px; padding: 0.75rem; overflow-x: auto; }
        button.danger { background: transparent; color: #ef4444; border: 1px solid #ef4444; border-radius: 6px; padding: 0.4rem 1rem; cursor: pointer; }
        .error { color: #ef4444; margin-top: 0.5rem; } .muted { color: var(--hr-muted); }
        .empty { padding: 2rem; text-align: center; color: var(--hr-muted); }
        .tabs { display: flex; gap: 0.5rem; margin-bottom: 1rem; }
        .tabs a { padding: 0.35rem 0.9rem; border: 1px solid var(--hr-border); border-radius: 9999px; color: var(--hr-muted); font-size: 0.85rem; }
        .tabs a.active { color: var(--hr-text); border-color: var(--hr-accent); background: var(--hr-surface); }
        .filters { display: flex; flex-wrap: wrap; gap: 1rem; margin-bottom: 1rem; font-size: 0.85rem; color: var(--hr-muted); }
        .filters select { margin-left: 0.4rem; background: var(--hr-card); color: var(--hr-text); border: 1px solid var(--hr-border); border-radius: 6px; padding: 0.2rem 0.4rem; }
        tr.group th { background: var(--hr-surface); color: var(--hr-text); text-transform: none; letter-spacing: 0; font-size: 0.85rem; }
    </style>`

var errorTmpl = template.Must(template.New("error").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>{{.Status}}</title></head>
<body style="font-family: system-ui; padding: 2rem"><h1>{{.Status}} {{.Text}}</h1>
<p>Log in through sthings-portal, or send a bearer token.</p></body></html>`))

// rowDef is one order row (a listRow); Wide adds the orderer and the group
// (scope=all). data-group lets the page place live rows in their group.
const rowDef = `{{define "row"}}{{$wide := .Wide}}{{$groups := .Groups}}{{$owner := .Owner}}{{with .Order}}<tr id="row-{{.Name}}" data-group="{{join $groups ", "}}">
  <td><a href="ui/orders/{{.Name}}"><code>{{.Name}}</code></a></td>
  <td>{{.Spec.Template}}</td>
  <td>{{.Spec.Placement.ManagementCluster}}</td>
  <td><span class="pill {{phaseClass .Status.Phase}}">{{if .Status.Phase}}{{.Status.Phase}}{{else}}Pending{{end}}</span></td>
  <td>{{with .Status.Delivery}}{{with .PullRequest}}<a href="{{.URL}}" target="_blank" rel="noopener">#{{.Number}}</a> <span class="muted">{{.State}}</span>{{end}}{{end}}</td>
  <td>{{$gone := eq .Status.Phase "Deleted"}}{{with .Status.Live}}{{if .Ready}}<span class="pill ok">Ready</span>{{else if .Found}}<span class="pill busy">building</span>{{else if $gone}}<span class="pill muted">gone</span>{{else}}<span class="muted">not seen</span>{{end}} {{with .Address}}<code>{{.}}</code>{{end}}{{else}}<span class="muted">–</span>{{end}}</td>
  {{if $wide}}<td>{{with .Spec.RequestedBy}}<code>{{.}}</code>{{else}}<span class="muted">–</span>{{end}}</td>
  <td>{{if $owner}}<code title="owner {{$owner}}">{{groupName $owner}}</code>{{else if $groups}}<span class="muted" title="no owner: the orderer's groups {{join $groups ", "}}">{{groupNames $groups}}</span>{{else}}<span class="muted">–</span>{{end}}</td>{{end}}
  <td class="muted">{{ago .CreationTimestamp.Time}}</td>
</tr>{{end}}{{end}}`

// rowsDef is the table body: rows, with a header row per group when sorted
// by group.
const rowsDef = `{{define "rows"}}{{$by := .View.ByGroup}}{{$cols := 7}}{{if .View.All}}{{$cols = 9}}{{end}}{{$prev := "\x00"}}{{range .Rows}}{{if $by}}{{$g := .GroupKey}}{{if ne $g $prev}}<tr class="group" data-group-head="{{$g}}"><th colspan="{{$cols}}" title="{{$g}}">{{if $g}}{{.GroupLabel}}{{else}}No group{{end}}</th></tr>{{$prev = $g}}{{end}}{{end}}{{template "row" .}}{{else}}<tr id="empty"><td colspan="{{$cols}}" class="empty">{{if .View.All}}No orders to show.{{else}}No orders yet. Order through the claims CLI or Backstage.{{end}}</td></tr>{{end}}{{end}}`

var rowTmpl = template.Must(template.New("rowonly").Funcs(funcs).Parse(rowDef + `{{template "row" .}}`))

var rowsTmpl = template.Must(template.New("rowsonly").Funcs(funcs).Parse(rowDef + rowsDef + `{{template "rows" .}}`))

var listTmpl = template.Must(template.New("list").Funcs(funcs).Parse(rowDef + rowsDef + `<!DOCTYPE html>
<html lang="en"><head>
    <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
    ` + pageHead + `
    <title>{{if .View.All}}All orders{{else}}My orders{{end}} · machinery-order-service</title>
    ` + styles + `
</head><body>
    <div class="embedded-bar"><span class="embedded-sub">{{if .View.All}}All orders{{else}}My orders{{end}}</span><span class="embedded-sub">{{.Page.User}}</span></div>
    <div class="container">
        <div class="banner">
            <h1>{{if .View.All}}All orders{{else}}My orders{{end}}</h1>
            <p class="subtitle">{{if .View.All}}{{if .View.Admin}}Every order (admin){{else}}Yours and your teams' orders{{end}}{{else if .Page.User}}Orders of <code>{{.Page.User}}</code>{{else}}All orders (no login: auth is off){{end}} · updated live</p>
        </div>
        <nav class="tabs">
            <a href="ui/"{{if not .View.All}} class="active"{{end}}>My orders</a>
            <a href="ui/?scope=all"{{if .View.All}} class="active"{{end}}>{{if .View.Admin}}All orders{{else}}All I may see{{end}}</a>
            <a href="ui/inbox">Inbox{{with .Unread}} ({{.}}){{end}}</a>
        </nav>
        {{if .View.All}}
        <form class="filters" method="get" action="ui/">
            <input type="hidden" name="scope" value="all">
            <label>Group <select name="group" onchange="this.form.submit()">
                <option value="">All groups</option>
                {{$sel := .View.Group}}{{range .View.Groups}}<option value="{{.}}"{{if eq . $sel}} selected{{end}}>{{groupName .}}</option>{{end}}
                <option value="-"{{if eq .View.Group "-"}} selected{{end}}>No group</option>
            </select></label>
            <label>Sort <select name="sort" onchange="this.form.submit()">
                <option value="">Newest first</option>
                <option value="group"{{if .View.ByGroup}} selected{{end}}>By group</option>
            </select></label>
            <noscript><button type="submit">Apply</button></noscript>
        </form>
        {{end}}
        <table>
            <thead><tr><th>Order</th><th>Template</th><th>Cluster</th><th>Phase</th><th>Pull request</th><th>Live</th>{{if .View.All}}<th>Requested by</th><th>Group</th>{{end}}<th>Age</th></tr></thead>
            <tbody id="orders" data-by-group="{{.View.ByGroup}}">{{template "rows" .}}</tbody>
        </table>
    </div>
    <script>
    (function () {
        var tbody = document.getElementById('orders');
        var byGroup = tbody.dataset.byGroup === 'true';
        var es = new EventSource('ui/events{{with .View.Query}}?{{.}}{{end}}');
        es.addEventListener('order', function (ev) {
            var t = document.createElement('tbody');
            t.innerHTML = ev.data;
            var row = t.firstElementChild;
            if (!row) return;
            var old = document.getElementById(row.id);
            if (row.dataset.deleted) { if (old) old.remove(); return; }
            var empty = document.getElementById('empty');
            if (empty) empty.remove();
            if (old) { old.replaceWith(row); return; }
            if (!byGroup) { tbody.prepend(row); return; }
            // Grouped: newest first within the group; a new group needs its
            // header, so the page reloads.
            var head = Array.prototype.find.call(tbody.querySelectorAll('tr[data-group-head]'),
                function (h) { return h.dataset.groupHead === row.dataset.group; });
            if (head) head.after(row); else location.reload();
        });
    })();
    </script>
</body></html>`))

// swapErrors makes an action form show a refusal: htmx 2 swaps nothing on a
// 4xx/5xx by default, so the answer (<p class="error">, UI.after) goes into
// the form's .result instead of the detail (#52).
const swapErrors = `hx-on::before-swap="if (event.detail.xhr.status >= 400) { event.detail.shouldSwap = true; event.detail.isError = false; event.detail.target = this.querySelector('.result'); }"`

const detailBodyDef = `{{define "body"}}{{with .Order}}
<div class="card">
  <dl class="grid">
    <dt>Order ID</dt><dd><code>{{.Name}}</code></dd>
    <dt>Phase</dt><dd><span class="pill {{phaseClass .Status.Phase}}">{{if .Status.Phase}}{{.Status.Phase}}{{else}}Pending{{end}}</span> <span class="muted">{{.Status.Message}}</span></dd>
    <dt>Template</dt><dd>{{.Spec.Template}}</dd>
    <dt>Management cluster</dt><dd>{{.Spec.Placement.ManagementCluster}}</dd>
    {{with .Spec.RequestedBy}}<dt>Requested by</dt><dd><code>{{.}}</code></dd>{{end}}
    {{with .Spec.Reason}}<dt>Reason</dt><dd>{{.}}</dd>{{end}}
    {{with .Spec.Decision}}<dt>{{.Decision}}</dt><dd><code>{{.By}}</code>{{with .Rule}} <span class="muted">rule {{.}}</span>{{end}}{{with .Comment}} &mdash; {{.}}{{end}}</dd>{{end}}
    {{with .Spec.AutoMerge}}<dt>Auto-merge</dt><dd>rule <code>{{.Rule}}</code></dd>{{end}}
    {{with .Spec.Lifetime}}<dt>Lifetime</dt><dd>{{lifetime .Requested.Duration}} <span class="muted">{{if eq .Source "default"}}the cluster's default{{else}}asked for at the order{{end}}{{with .Rule}}, rule {{.}}{{end}}{{with .Limit}}; extendable until {{.UTC.Format "2006-01-02 15:04"}} UTC{{end}}{{with .Extensions}}; extended {{len .}}&times;{{end}}</span></dd>{{end}}
    {{if not (or .Status.Phase.Terminal .TornDown)}}{{with .ExpiresAt}}<dt>Expires</dt><dd>{{.UTC.Format "2006-01-02 15:04:05"}} UTC <span class="muted">{{in .Time}}; then the service asks for its teardown (cancels it before the merge)</span></dd>{{end}}{{end}}
    {{$paused := .LifetimePaused}}{{with .Status.Capacity}}<dt>Capacity</dt><dd>pool <code>{{.Pool}}</code>{{if not .AdmittedAt}}{{with .Position}} <strong>position {{.}}</strong>{{end}} <span class="muted">{{.Reason}}{{with .Deadline}}; cancelled at {{.UTC.Format "2006-01-02 15:04"}} UTC when nothing gets free{{end}}{{if $paused}}; the lifetime starts after the wait{{end}}</span>{{end}}</dd>{{end}}
    {{with .Status.Delivery}}
      {{with .PullRequest}}<dt>Pull request</dt><dd><a href="{{.URL}}" target="_blank" rel="noopener">#{{.Number}}</a> <span class="muted">{{.State}}</span></dd>{{end}}
      {{with .Branch}}<dt>Branch</dt><dd><code>{{.}}</code></dd>{{end}}
      {{with .CommitSHA}}<dt>Commit</dt><dd><code>{{short .}}</code></dd>{{end}}
      {{with .MergeSHA}}<dt>Merge</dt><dd><code>{{short .}}</code></dd>{{end}}
    {{end}}
    {{with .Status.Teardown}}{{with .Delivery}}{{with .PullRequest}}<dt>Teardown</dt><dd><a href="{{.URL}}" target="_blank" rel="noopener">#{{.Number}}</a> <span class="muted">{{.State}}</span></dd>{{end}}{{end}}{{with .Outcome}}<dt>Teardown outcome</dt><dd>{{.}}</dd>{{end}}{{end}}
    {{with .Status.Change}}{{with .Delivery}}{{with .PullRequest}}<dt>Change</dt><dd><a href="{{.URL}}" target="_blank" rel="noopener">#{{.Number}}</a> <span class="muted">{{.State}}</span></dd>{{end}}{{end}}{{with .Outcome}}<dt>Change outcome</dt><dd>{{.}}</dd>{{end}}{{with .Run}}<dt>Resize run</dt><dd><code>{{.}}</code></dd>{{end}}{{with .RunNote}}<dt>Resize run</dt><dd class="muted">none: {{.}}</dd>{{end}}{{end}}
    {{with .Spec.Change}}{{with .Run}}{{if .NotBefore}}<dt>Resize window</dt><dd>{{.Reboot}}: {{.NotBefore.UTC.Format "2006-01-02 15:04"}} &ndash; {{.Expires.UTC.Format "2006-01-02 15:04"}} UTC</dd>{{end}}{{end}}{{with .Reason}}<dt>Change reason</dt><dd>{{.}}</dd>{{end}}{{with .Decision}}<dt>Change {{.Decision}}</dt><dd><code>{{.By}}</code>{{with .Rule}} <span class="muted">rule {{.}}</span>{{end}}{{with .Comment}} &mdash; {{.}}{{end}}</dd>{{end}}{{end}}
    {{with .Spec.Teardown}}{{with .Reason}}<dt>Teardown reason</dt><dd>{{.}}</dd>{{end}}{{with .Decision}}<dt>Teardown {{.Decision}}</dt><dd><code>{{.By}}</code>{{with .Rule}} <span class="muted">rule {{.}}</span>{{end}}{{with .Comment}} &mdash; {{.}}{{end}}</dd>{{end}}{{end}}
    {{with .Status.Flux}}<dt>Flux</dt><dd><code>{{.LastAppliedRevision}}</code></dd>{{end}}
    {{with .Status.XRRef}}<dt>XR</dt><dd><code>{{.Kind}} {{if .Namespace}}{{.Namespace}}/{{end}}{{.Name}}</code></dd>{{end}}
    {{$gone := eq .Status.Phase "Deleted"}}{{with .Status.Live}}<dt>Live</dt><dd>{{if .Ready}}<span class="pill ok">Ready</span>{{else if .Found}}<span class="pill busy">building</span>{{else if $gone}}<span class="pill muted">gone</span>{{else}}<span class="muted">not seen by machinery yet</span>{{end}} {{with .Address}}<code>{{.}}</code>{{end}} <span class="muted">{{.StatusMessage}}{{if and $gone .LastSeenAt}}last seen {{.LastSeenAt.UTC.Format "2006-01-02 15:04:05"}}{{end}}</span></dd>
      {{$info := .Info}}{{range infoKeys .Info}}<dt>{{.}}</dt><dd><code>{{index $info .}}</code></dd>{{end}}{{end}}
  </dl>
</div>
{{with usageView .Status.Usage}}{{if or .Template .Cluster .Platform .Text .Error}}
<h2>How to use</h2>
{{range .Template}}<div class="card usage" data-kind="template"><h3>{{.Title}}</h3>{{markdown .Text}}</div>{{end}}
{{$open := .ClusterOpen}}{{range .Cluster}}<details class="card usage" data-kind="cluster" id="usage-cluster"{{if $open}} open{{end}}><summary><h3>{{.Title}}</h3></summary>{{markdown .Text}}</details>{{end}}
{{with .Text}}<div class="card usage">{{markdown .}}</div>{{end}}
{{with .Platform}}<details class="card usage" data-kind="platform" id="usage-platform"><summary><h3>Platform details</h3></summary>{{range .}}<h4>{{.Title}}</h4>{{markdown .Text}}{{end}}</details>{{end}}
{{with .Error}}<p class="muted">The usage text could not be rendered in full: {{.}}</p>{{end}}
{{end}}{{end}}
<h2>Timeline</h2>
<ol class="timeline">{{range timeline .}}<li class="{{.State}}"><strong>{{.Phase}}</strong>{{with .Time}}<small>{{.}}</small>{{end}}{{with .Message}}<small>{{.}}</small>{{end}}{{range .Notes}}<small class="note">{{.}}</small>{{end}}</li>{{end}}</ol>
<details class="history"><summary>History (UTC, oldest first)</summary>
<table><thead><tr><th>Time</th><th>Phase</th><th>Event</th><th>Message</th></tr></thead><tbody>
{{range history .}}<tr><td>{{.Time}}</td><td>{{.Phase}}</td><td>{{.Event}}</td><td>{{.Message}}</td></tr>
{{end}}</tbody></table></details>
{{end}}
{{if .CanCancel}}
<h2>Cancel</h2>
<form hx-post="ui/orders/{{.Order.Name}}/cancel" hx-target="#detail" hx-confirm="Cancel this order? Its pull request is closed and nothing is built."
      ` + swapErrors + `>
  <input type="hidden" name="resourceVersion" value="{{.Order.ResourceVersion}}">
  <button class="danger" type="submit">Cancel order</button>
  <div class="result"></div>
</form>
{{end}}
{{if or .CanApprove .CanReject}}{{$td := eq .Order.Status.Phase "TeardownPROpen"}}{{$ch := eq .Order.Status.Phase "ChangePROpen"}}
<h2>{{if $td}}Teardown approval{{else if $ch}}Change approval{{else}}Approval{{end}}</h2>
{{if $ch}}<p class="muted">Approve: the service merges the change pull request once its checks pass, and Flux applies the change. Reject: it closes the change pull request and the order stays as it is. Both are recorded with your name in the history and on the pull request.</p>
{{else if $td}}<p class="muted">Approve: the service merges the teardown pull request once its checks pass, and the resource is <strong>deleted</strong>. Reject: it closes the teardown pull request and the order stays as it is. Both are recorded with your name in the history and on the pull request.</p>
{{else}}<p class="muted">Approve: the service merges the pull request once its checks pass. Reject: it closes the pull request and cancels the order. Both are recorded with your name in the history and on the pull request.</p>{{end}}
{{if .CanApprove}}
<form hx-post="ui/orders/{{.Order.Name}}/approve" hx-target="#detail" hx-confirm="{{if $td}}Approve this teardown? The service merges its pull request once its checks pass and the resource is deleted.{{else if $ch}}Approve this change? The service merges its pull request once its checks pass.{{else}}Approve this order? The service merges its pull request once its checks pass.{{end}}"
      ` + swapErrors + `>
  <input type="hidden" name="resourceVersion" value="{{.Order.ResourceVersion}}">
  <input type="text" name="comment" maxlength="500" placeholder="Comment (optional)">
  <button {{if $td}}class="danger" {{end}}type="submit">{{if $td}}Approve teardown{{else if $ch}}Approve change{{else}}Approve{{end}}</button>
  <div class="result"></div>
</form>
{{end}}
{{if .CanReject}}
<form hx-post="ui/orders/{{.Order.Name}}/reject" hx-target="#detail" hx-confirm="{{if $td}}Reject this teardown? Its pull request is closed and the order stays.{{else if $ch}}Reject this change? Its pull request is closed and the order stays as it is.{{else}}Reject this order? Its pull request is closed and the order cancelled.{{end}}"
      ` + swapErrors + `>
  <input type="hidden" name="resourceVersion" value="{{.Order.ResourceVersion}}">
  <input type="text" name="reason" maxlength="500" required placeholder="Reason (required)">
  <button {{if not (or $td $ch)}}class="danger" {{end}}type="submit">{{if $td}}Reject teardown{{else if $ch}}Reject change{{else}}Reject{{end}}</button>
  <div class="result"></div>
</form>
{{end}}
{{end}}
{{if .CanExtend}}
<h2>Extend</h2>
<p class="muted">Moves the expiry later, counted from now{{with .Order.Spec.Lifetime.Limit}}, up to {{.UTC.Format "2006-01-02 15:04"}} UTC at the latest{{end}}. Empty: by {{lifetime .Order.Spec.Lifetime.Requested.Duration}}.{{if eq .Order.Status.Phase "TeardownPROpen"}} The service then closes its teardown pull request.{{end}}</p>
<form hx-post="ui/orders/{{.Order.Name}}/extend" hx-target="#detail"
      ` + swapErrors + `>
  <input type="hidden" name="resourceVersion" value="{{.Order.ResourceVersion}}">
  <input type="text" name="lifetime" maxlength="20" placeholder="e.g. 7d, 36h (optional)">
  <button type="submit">Extend</button>
  <div class="result"></div>
</form>
{{end}}
{{if .CanTearDown}}
<h2>Tear down</h2>
<form hx-post="ui/orders/{{.Order.Name}}/teardown" hx-target="#detail" hx-confirm="Tear this order down? A delete-claim pull request removes its file; merging it deletes the object."
      ` + swapErrors + `>
  <input type="hidden" name="resourceVersion" value="{{.Order.ResourceVersion}}">
  <input type="text" name="reason" maxlength="500" placeholder="Reason (optional)">
  <button class="danger" type="submit">Tear down</button>
  <div class="result"></div>
</form>
{{end}}
{{if .CanDismiss}}
<h2>Dismiss</h2>
<p class="muted">Closes the order for good once nothing of it is left: no file on the base branch, no branch, no open pull request, no XR. The service checks that itself and says what is still there.</p>
<form hx-post="ui/orders/{{.Order.Name}}/dismiss" hx-target="#detail" hx-confirm="Dismiss this order? It stays in the history but leaves the lists."
      ` + swapErrors + `>
  <input type="hidden" name="resourceVersion" value="{{.Order.ResourceVersion}}">
  <input type="text" name="reason" maxlength="500" placeholder="Reason (optional)">
  <button class="danger" type="submit">Dismiss</button>
  <div class="result"></div>
</form>
{{end}}
<h2>Files</h2>
{{range .Files}}<details><summary><code>{{.Path}}</code></summary><pre>{{.Content}}</pre></details>{{else}}<p class="muted">Not rendered yet.</p>{{end}}
{{end}}`

var detailBodyTmpl = template.Must(template.New("detailBody").Funcs(funcs).Parse(detailBodyDef + `{{template "body" .}}`))

var detailTmpl = template.Must(template.New("detail").Funcs(funcs).Parse(detailBodyDef + `<!DOCTYPE html>
<html lang="en"><head>
    <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
    ` + pageHead + `
    <title>{{.Order.Name}} · machinery-order-service</title>
    <script src="ui/static/htmx.min.js"></script>
    ` + styles + `
</head><body>
    <div class="embedded-bar"><span class="embedded-sub"><a href="ui/">My orders</a> › {{.Order.Name}}</span></div>
    <div class="container">
        <div class="banner">
            <p><a href="ui/">← My orders</a></p>
            <h1>Order {{.Order.Name}}</h1>
            <p class="subtitle">{{.Order.Spec.Template}} on {{.Order.Spec.Placement.ManagementCluster}} · updated live</p>
        </div>
        <div id="detail">{{template "body" .}}</div>
    </div>
    <script>
    (function () {
        var es = new EventSource('ui/events?id={{.Order.Name}}');
        es.addEventListener('order', function () {
            htmx.ajax('GET', 'ui/orders/{{.Order.Name}}/body', '#detail');
        });
        // A folded part the reader opened (or closed) stays so across the
        // live updates, which replace #detail.
        var folded = {};
        document.addEventListener('toggle', function (e) {
            if (e.target.id) folded[e.target.id] = e.target.open;
        }, true);
        document.body.addEventListener('htmx:afterSwap', function () {
            for (var id in folded) {
                var d = document.getElementById(id);
                if (d && d.open !== folded[id]) d.open = folded[id];
            }
        });
    })();
    </script>
</body></html>`))
