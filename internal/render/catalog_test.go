package render_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stuttgart-things/machinery-order-service/internal/render"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

func TestCatalogReadsOnlyWithTheCallersToken(t *testing.T) {
	cma := rendertest.NewCatalog(t)
	cma.Templates["dev"] = []map[string]any{rendertest.ClaimTemplate("small", "", "", nil)}
	cma.Templates["svc"] = []map[string]any{rendertest.ClaimTemplate("everything", "", "", nil)}
	c := &render.Client{BaseURL: cma.URL, Service: func(context.Context) (string, error) { return "svc", nil }}

	if _, err := c.ListTemplates(context.Background(), ""); !errors.Is(err, render.ErrNoCallerToken) {
		t.Errorf("list without a caller token: %v", err)
	}
	if _, err := c.GetTemplate(context.Background(), "everything", ""); !errors.Is(err, render.ErrNoCallerToken) {
		t.Errorf("get without a caller token: %v", err)
	}
	if n := cma.CallCount(); n != 0 {
		t.Fatalf("claim-machinery-api asked %d times without a caller token", n)
	}

	items, err := c.ListTemplates(context.Background(), "dev")
	if err != nil || len(items) != 1 {
		t.Fatalf("%v %d", err, len(items))
	}
	if got := cma.Calls[0][2]; got != "Bearer dev" {
		t.Errorf("sent %q", got)
	}
	// claim-machinery-api serves another role's template on the detail,
	// with mayOrder false: passed on as it is
	raw, err := c.GetTemplate(context.Background(), "everything", "dev")
	if err != nil || !strings.Contains(string(raw), `"mayOrder":false`) {
		t.Errorf("another token's template: %v %s", err, raw)
	}
	if _, err := c.GetTemplate(context.Background(), "nope", "dev"); err == nil {
		t.Error("unknown template")
	} else if ae := (*render.APIError)(nil); !errors.As(err, &ae) || ae.Status != 404 || ae.Message != "template not found" {
		t.Errorf("%v", err)
	}
}

func TestDeclaredXR(t *testing.T) {
	for name, tc := range map[string]struct {
		raw     string
		kind    string
		wantErr bool
	}{
		"none":       {`{"spec":{"type":"x"}}`, "", false},
		"empty":      {`{"spec":{"xr":{}}}`, "", false},
		"declared":   {`{"spec":{"xr":{"apiVersion":"g.example.com/v1","kind":"K"}}}`, "K", false},
		"no kind":    {`{"spec":{"xr":{"apiVersion":"g.example.com/v1"}}}`, "", true},
		"not a JSON": {`nope`, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			xr, err := render.DeclaredXR([]byte(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v", err)
			}
			got := ""
			if xr != nil {
				got = xr.Kind
			}
			if got != tc.kind {
				t.Errorf("kind %q", got)
			}
		})
	}
}

func TestTemplateCarriesTheDeclaredXR(t *testing.T) {
	cma := rendertest.NewCatalog(t)
	cma.Templates["dev"] = []map[string]any{rendertest.ClaimTemplate("bucket", "storage.example.com/v1alpha1", "Bucket", nil)}
	c := &render.Client{BaseURL: cma.URL}
	tmpl, err := c.Template(context.Background(), "bucket", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.XR == nil || tmpl.XR.Kind != "Bucket" || tmpl.XR.APIVersion != "storage.example.com/v1alpha1" {
		t.Errorf("%+v", tmpl.XR)
	}
}
