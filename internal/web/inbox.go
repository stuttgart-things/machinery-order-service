package web

import (
	"html/template"
	"net/http"

	"github.com/stuttgart-things/machinery-order-service/internal/api"
)

// The inbox (#73): the order messages (#72) for the caller (Mine), for one
// of its groups (Group) or every message (All, admins). Read marks are per
// user; the list refreshes itself every 30s.
//
//	ui/inbox?view=mine|group|all
//	ui/inbox/rows?view=…           the table body (refresh)
//	POST ui/inbox/{id}/read        marks one read, answers its row

type inboxData struct {
	Page     page
	View     string
	Admin    bool
	Messages []api.InboxMessage
	Unread   int
	Error    string
}

func (u *UI) inboxData(r *http.Request, c *api.Caller) inboxData {
	view := r.URL.Query().Get("view")
	if view != api.ViewGroup && view != api.ViewAll {
		view = api.ViewMine
	}
	d := inboxData{Page: u.page(r, c), View: view, Admin: u.API.IsAdmin(c)}
	ms, err := u.API.Messages(r.Context(), c, view, false)
	if err != nil {
		d.Error = err.Error()
	}
	d.Messages = ms
	for _, m := range ms {
		if !m.Read && !m.Done {
			d.Unread++
		}
	}
	return d
}

func (u *UI) inbox(w http.ResponseWriter, r *http.Request) {
	c, ok := u.authorize(w, r)
	if !ok {
		return
	}
	d := u.inboxData(r, c)
	if d.Error == api.ErrNotAdmin.Error() {
		w.WriteHeader(http.StatusForbidden)
	}
	render(w, inboxTmpl, d)
}

func (u *UI) inboxRows(w http.ResponseWriter, r *http.Request) {
	c, ok := u.authorize(w, r)
	if !ok {
		return
	}
	render(w, inboxRowsTmpl, u.inboxData(r, c))
}

func (u *UI) inboxRead(w http.ResponseWriter, r *http.Request) {
	c, ok := u.authorize(w, r)
	if !ok {
		return
	}
	m, code, err := u.API.MarkRead(r.Context(), c, r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	render(w, inboxRowTmpl, m)
}

const inboxRowDef = `{{define "msg"}}<tr id="msg-{{.ID}}" class="{{if not (or .Read .Done)}}unread{{end}}">
  <td class="muted" title="{{.Time.UTC.Format "2006-01-02 15:04:05"}} UTC">{{ago .Time}}</td>
  <td><span class="pill {{sevClass .Severity}}">{{.Phase}}</span></td>
  <td><strong>{{.Title}}</strong><div class="usage">{{markdown .Text}}</div>{{with .URL}}<a href="{{.}}" target="_blank" rel="noopener">{{.}}</a>{{end}}</td>
  <td><a href="ui/orders/{{.OrderID}}"><code>{{.OrderID}}</code></a><br><span class="muted" title="recipient">{{groupName .Recipient}}</span></td>
  <td>{{if .Read}}<span class="muted">read</span>{{else if .Done}}<span class="muted" title="the order no longer waits for this">done</span>{{else}}<button class="plain" hx-post="ui/inbox/{{.ID}}/read" hx-target="#msg-{{.ID}}" hx-swap="outerHTML">Mark read</button>{{end}}</td>
</tr>{{end}}`

const inboxRowsDef = `{{define "msgs"}}{{range .Messages}}{{template "msg" .}}{{else}}<tr><td colspan="5" class="empty">{{if .Error}}{{.Error}}{{else}}No messages.{{end}}</td></tr>{{end}}{{end}}`

var inboxRowTmpl = template.Must(template.New("inboxRow").Funcs(funcs).Parse(inboxRowDef + `{{template "msg" .}}`))

var inboxRowsTmpl = template.Must(template.New("inboxRows").Funcs(funcs).Parse(inboxRowDef + inboxRowsDef + `{{template "msgs" .}}`))

var inboxTmpl = template.Must(template.New("inbox").Funcs(funcs).Parse(inboxRowDef + inboxRowsDef + `<!DOCTYPE html>
<html lang="en"><head>
    <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
    ` + pageHead + `
    <title>Inbox · machinery-order-service</title>
    ` + styles + `
    <style>
        tr.unread td { background: var(--hr-surface); } tr.unread strong::before { content: "● "; color: var(--hr-accent); }
        td .usage { margin: 0.4rem 0; }
        button.plain { background: transparent; color: var(--hr-accent); border: 1px solid var(--hr-border); border-radius: 6px; padding: 0.3rem 0.8rem; cursor: pointer; }
        .pill.warn { color: #f59e0b; border-color: #f59e0b; }
    </style>
    <script src="ui/static/htmx.min.js"></script>
</head><body>
    <div class="embedded-bar"><span class="embedded-sub">Inbox</span><span class="embedded-sub">{{.Page.User}}</span></div>
    <div class="container">
        <div class="banner">
            <h1>Inbox</h1>
            <p class="subtitle">Messages about orders{{with .Page.User}} for <code>{{.}}</code>{{end}} · {{.Unread}} unread</p>
        </div>
        <nav class="tabs">
            <a href="ui/">My orders</a>
            <a href="ui/inbox?view=mine"{{if eq .View "mine"}} class="active"{{end}}>Mine</a>
            <a href="ui/inbox?view=group"{{if eq .View "group"}} class="active"{{end}}>Group</a>
            {{if .Admin}}<a href="ui/inbox?view=all"{{if eq .View "all"}} class="active"{{end}}>All</a>{{end}}
        </nav>
        <table>
            <thead><tr><th>When</th><th>Phase</th><th>Message</th><th>Order</th><th></th></tr></thead>
            <tbody id="messages" hx-get="ui/inbox/rows?view={{.View}}" hx-trigger="every 30s" hx-swap="innerHTML">{{template "msgs" .}}</tbody>
        </table>
    </div>
</body></html>`))
