package render_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stuttgart-things/machinery-order-service/internal/render"
)

func TestRender(t *testing.T) {
	var gotAuth string
	var gotParams map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/claim-templates/native-vm/order" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("notify") != "false" {
			t.Errorf("notify = %q, want false: the service sends its own order messages", r.URL.Query().Get("notify"))
		}
		gotAuth = r.Header.Get("Authorization")
		var body struct {
			Parameters map[string]any `json:"parameters"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotParams = body.Parameters
		if body.Parameters["size"] == "huge" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid parameters","fields":{"size":"not allowed"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "x", "kind": "OrderResponse", "rendered": "kind: A\n",
			"parameters": map[string]any{"name": body.Parameters["name"], "size": "medium"}})
	}))
	defer srv.Close()

	c := &render.Client{BaseURL: srv.URL, Service: func(context.Context) (string, error) { return "svc", nil }}
	out, err := c.Render(context.Background(), "native-vm", map[string]any{"name": "demo"}, "")
	if err != nil || out != "kind: A\n" {
		t.Fatalf("render: %q %v", out, err)
	}
	if gotAuth != "Bearer svc" || gotParams["name"] != "demo" {
		t.Errorf("service token: auth %q params %v", gotAuth, gotParams)
	}

	// The parameters the API rendered with (its defaults included).
	out, eff, err := c.RenderEffective(context.Background(), "native-vm", map[string]any{"name": "demo"}, "")
	if err != nil || out != "kind: A\n" || eff["name"] != "demo" || eff["size"] != "medium" {
		t.Errorf("effective: %q %v %v", out, eff, err)
	}

	if _, err := c.Render(context.Background(), "native-vm", nil, "caller"); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer caller" {
		t.Errorf("caller token not forwarded: %q", gotAuth)
	}

	_, err = c.Render(context.Background(), "native-vm", map[string]any{"size": "huge"}, "")
	var ae *render.APIError
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Fields["size"] != "not allowed" || !render.IsCallerError(err) {
		t.Errorf("want a 400 with fields, got %v", err)
	}
}

func TestTemplate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"native-vm"},"spec":{"type":"xr-native-vm","usage":"ssh {{ .params.name }}","parameters":[
			{"name":"size","default":"medium"},
			{"name":"requested_by","identity":"user"},
			{"name":"owner","identity":"owner"}]}}`))
	}))
	defer srv.Close()
	c := &render.Client{BaseURL: srv.URL}
	tmpl, err := c.Template(context.Background(), "native-vm", "")
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Type != "xr-native-vm" || tmpl.Defaults["size"] != "medium" || tmpl.Identity["requested_by"] != "user" || tmpl.Identity["owner"] != "owner" || len(tmpl.Identity) != 2 || tmpl.Usage != "ssh {{ .params.name }}" {
		t.Errorf("template %+v", tmpl)
	}
}

// TestTemplateError: Template reads claim-machinery-api's error body like
// Render, so a refusal of the caller's token (#38 makes the template read
// the first call with it) is the message, not raw JSON.
func TestTemplateError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/claim-templates/secret":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"template secret: not allowed for this caller"}`))
		case "/api/v1/claim-templates/bad":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid parameters","fields":{"profile":"unknown"}}`))
		default:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("<html>bad gateway</html>"))
		}
	}))
	defer srv.Close()
	c := &render.Client{BaseURL: srv.URL}

	_, err := c.Template(context.Background(), "secret", "caller")
	var ae *render.APIError
	if !errors.As(err, &ae) || ae.Status != 403 || ae.Message != "template secret: not allowed for this caller" || !render.IsCallerError(err) {
		t.Errorf("want a 403 with the message, got %v", err)
	}
	_, err = c.Template(context.Background(), "bad", "caller")
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Message != "invalid parameters" || ae.Fields["profile"] != "unknown" {
		t.Errorf("want a 400 with fields, got %v", err)
	}
	_, err = c.Template(context.Background(), "other", "caller")
	if !errors.As(err, &ae) || ae.Status != 502 || ae.Message != "<html>bad gateway</html>" || !render.IsUnavailable(err) {
		t.Errorf("want a 502 with the body, got %v", err)
	}
}

// TestRenderRetry (#44): one retry when claim-machinery-api is unavailable
// (a cold render can outlast the gateway's timeout), none for the
// caller's errors.
func TestRenderRetry(t *testing.T) {
	var calls int
	answers := []int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := calls
		calls++
		if i < len(answers) && answers[i] != http.StatusOK {
			w.WriteHeader(answers[i])
			_, _ = w.Write([]byte("upstream connect error or disconnect/reset before headers. reset reason: connection termination"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rendered": "kind: A\n"})
	}))
	defer srv.Close()
	c := &render.Client{BaseURL: srv.URL, RetryDelay: time.Millisecond}
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		answers []int
		calls   int
		status  int // 0: success
	}{
		{"503 then warm", []int{503, 200}, 2, 0},
		{"502 then warm", []int{502, 200}, 2, 0},
		{"504 then warm", []int{504, 200}, 2, 0},
		{"unavailable twice", []int{503, 503}, 2, 503},
		{"caller error: no retry", []int{400}, 1, 400},
		{"internal error: no retry", []int{500}, 1, 500},
	} {
		calls, answers = 0, tc.answers
		out, err := c.Render(ctx, "native-vm", nil, "")
		var ae *render.APIError
		switch {
		case calls != tc.calls:
			t.Errorf("%s: %d calls, want %d", tc.name, calls, tc.calls)
		case tc.status == 0 && (err != nil || out != "kind: A\n"):
			t.Errorf("%s: %q %v", tc.name, out, err)
		case tc.status != 0 && (!errors.As(err, &ae) || ae.Status != tc.status):
			t.Errorf("%s: %v, want %d", tc.name, err, tc.status)
		}
	}

	// no answer at all: unavailable too, retried once
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := dead.URL
	dead.Close()
	_, err := (&render.Client{BaseURL: url, RetryDelay: time.Millisecond}).Render(ctx, "native-vm", nil, "")
	if !render.IsUnavailable(err) {
		t.Errorf("connection refused: %v is not unavailable", err)
	}
	// retry off
	calls, answers = 0, []int{503, 200}
	if _, err := (&render.Client{BaseURL: srv.URL, RetryDelay: -1}).Render(ctx, "native-vm", nil, ""); err == nil || calls != 1 {
		t.Errorf("retry off: %d calls, %v", calls, err)
	}
	if render.IsUnavailable(context.Canceled) {
		t.Error("a cancelled request is not unavailable")
	}
}
