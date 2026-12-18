package binding

import (
	"context"
	"net/http"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/tool"
)

func TestTheSourceGivesDispatchTheCurrentBindingOfATool(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	source := NewSource(s.app)
	ctx := context.Background()
	read := func(tenant, set, name string) (tool.Binding, bool) {
		t.Helper()
		b, found, err := source.Binding(ctx, tenant, agent, set, name)
		if err != nil {
			t.Fatalf("Binding: %v", err)
		}
		return b, found
	}

	if _, found := read(s.tenant, SetTest, "lookup_order"); found {
		t.Errorf("a binding was found before any was set")
	}

	s.do(http.MethodPut, bindingPath(agent, SetTest, "lookup_order"), s.author, ordersBinding())
	if b, found := read(s.tenant, SetTest, "lookup_order"); !found || b != (tool.Binding{URL: ordersURL, SecretRef: ordersRef}) {
		t.Errorf("Binding = %+v, %v; want the one that was set", b, found)
	}
	for name, lookup := range map[string][3]string{
		"the other set":  {s.tenant, SetProduction, "lookup_order"},
		"another tool":   {s.tenant, SetTest, "send_email"},
		"another tenant": {unique("tenant"), SetTest, "lookup_order"},
	} {
		if b, found := read(lookup[0], lookup[1], lookup[2]); found {
			t.Errorf("%s: found %+v", name, b)
		}
	}

	replaced := body{"url": "https://orders.example.com/v2/lookup_order", "secret_ref": ordersRef}
	s.do(http.MethodPut, bindingPath(agent, SetTest, "lookup_order"), s.author, replaced)
	if b, found := read(s.tenant, SetTest, "lookup_order"); !found || b.URL != "https://orders.example.com/v2/lookup_order" {
		t.Errorf("Binding = %+v, %v; want the latest revision", b, found)
	}

	s.do(http.MethodDelete, bindingPath(agent, SetTest, "lookup_order"), s.author, nil)
	if b, found := read(s.tenant, SetTest, "lookup_order"); found {
		t.Errorf("a removed binding was found: %+v", b)
	}
}
