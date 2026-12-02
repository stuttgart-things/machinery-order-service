package rendertest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Catalog is a fake claim-machinery-api over HTTP for the template catalog
// (#51): the list and the detail depend on the bearer token, as with
// claim-machinery-api's role filter and profiles.
type Catalog struct {
	*httptest.Server
	mu sync.Mutex
	// Templates are the templates per bearer token (without "Bearer "):
	// the list. The detail serves a template of any token, as
	// claim-machinery-api does, with mayOrder false when it is not in the
	// caller's list.
	Templates map[string][]map[string]any
	// Refuse answers the detail of a template with this status and error,
	// per template name, whatever the token.
	Refuse map[string]int
	// Status, when set, answers every request with it (and an error body).
	Status int
	// OrderStatus and OrderBody answer POST .../order instead of a render.
	OrderStatus int
	OrderBody   map[string]any
	// Calls are the requests seen: method, path, Authorization header.
	Calls [][3]string
}

// NewCatalog starts the fake; it stops with the test.
func NewCatalog(t testing.TB) *Catalog {
	c := &Catalog{Templates: map[string][]map[string]any{}, Refuse: map[string]int{}}
	c.Server = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.Close)
	return c
}

// CallCount is the number of requests seen.
func (c *Catalog) CallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.Calls)
}

func (c *Catalog) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	authz := r.Header.Get("Authorization")
	c.Calls = append(c.Calls, [3]string{r.Method, r.URL.Path, authz})
	w.Header().Set("Content-Type", "application/json")
	reply := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if c.Status != 0 {
		reply(c.Status, map[string]string{"error": http.StatusText(c.Status)})
		return
	}
	tok, ok := strings.CutPrefix(authz, "Bearer ")
	if !ok {
		reply(http.StatusUnauthorized, map[string]string{"error": "no token"})
		return
	}
	mine := c.Templates[tok]
	rest, _ := strings.CutPrefix(r.URL.Path, "/api/v1/claim-templates")
	name := strings.TrimPrefix(rest, "/")
	switch {
	case r.Method == http.MethodGet && name == "":
		reply(http.StatusOK, map[string]any{"apiVersion": "api.claim-machinery.io/v1alpha1", "kind": "ClaimTemplateList", "items": mine})
	case r.Method == http.MethodGet:
		if st := c.Refuse[name]; st != 0 {
			reply(st, map[string]string{"error": "refused: " + name})
			return
		}
		find := func(list []map[string]any) map[string]any {
			for _, t := range list {
				if md, _ := t["metadata"].(map[string]any); md["name"] == name {
					return t
				}
			}
			return nil
		}
		if t := find(mine); t != nil {
			reply(http.StatusOK, withMayOrder(t, true))
			return
		}
		for _, other := range c.Templates {
			if t := find(other); t != nil {
				reply(http.StatusOK, withMayOrder(t, false))
				return
			}
		}
		reply(http.StatusNotFound, map[string]string{"error": "template not found"})
	case r.Method == http.MethodPost && strings.HasSuffix(name, "/order"):
		if c.OrderStatus != 0 {
			reply(c.OrderStatus, c.OrderBody)
			return
		}
		reply(http.StatusOK, map[string]any{"rendered": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"})
	default:
		reply(http.StatusNotFound, map[string]string{"error": "no such route"})
	}
}

// ClaimTemplate builds a template as claim-machinery-api serves it, with
// the management_cluster parameter mc (nil: none) and spec.xr when kind is
// set.
func ClaimTemplate(name, apiVersion, kind string, mc map[string]any) map[string]any {
	params := []any{map[string]any{"name": "name", "type": "string", "required": true}}
	if mc != nil {
		p := map[string]any{"name": "management_cluster", "type": "string"}
		for k, v := range mc {
			p[k] = v
		}
		params = append(params, p)
	}
	spec := map[string]any{"type": "xr-test", "parameters": params}
	if kind != "" {
		spec["xr"] = map[string]any{"apiVersion": apiVersion, "kind": kind}
	}
	return map[string]any{"apiVersion": "api.claim-machinery.io/v1alpha1", "kind": "ClaimTemplate",
		"metadata": map[string]any{"name": name, "title": name}, "spec": spec}
}

func withMayOrder(t map[string]any, may bool) map[string]any {
	out := make(map[string]any, len(t)+1)
	for k, v := range t {
		out[k] = v
	}
	out["mayOrder"] = may
	return out
}
