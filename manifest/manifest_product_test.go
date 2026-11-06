package manifest

import (
	"reflect"
	"testing"
)

func TestManifest_ProductAndActors(t *testing.T) {
	src := "product: Sales-Portal\nactors:\n  - key: dealer\n    name: Dealer\ndomains:\n  billing:\n    name: Billing\n    product: pricing\n  web:\n    name: Web\n"
	m, err := Load([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for dom, want := range map[string]string{"billing": "pricing", "web": "sales-portal", "other": "sales-portal"} {
		if got := m.ProductOf(dom); got != want {
			t.Errorf("ProductOf(%q) = %q, want %q", dom, got, want)
		}
	}
	if len(m.Actors) != 1 || m.Actors[0].Key != "dealer" {
		t.Fatalf("actors = %+v", m.Actors)
	}

	m, err = Load([]byte(src + "externals:\n  vendors: [vendor-x]\n  internal_suffixes: [.internal]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Externals == nil || !reflect.DeepEqual(m.Externals.Vendors, []string{"vendor-x"}) ||
		!reflect.DeepEqual(m.Externals.InternalSuffixes, []string{".internal"}) {
		t.Fatalf("externals = %+v", m.Externals)
	}
}

func TestManifest_ProductKeyNormalized(t *testing.T) {
	a, b := NormalizeProductKey("Sales-Portal"), NormalizeProductKey("sales_portal")
	if a != "sales-portal" || b != "sales-portal" {
		t.Fatalf("got %q and %q", a, b)
	}
}

func TestManifest_NoProduct(t *testing.T) {
	m, err := Load([]byte("domains:\n  a:\n    name: A\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.ProductOf("a"); got != "" {
		t.Errorf("ProductOf = %q, want empty", got)
	}
	if len(m.Actors) != 0 {
		t.Errorf("actors = %+v", m.Actors)
	}
}

func TestManifest_ListFormatProduct(t *testing.T) {
	m, err := Load([]byte("domains:\n  - name: a\n    product: p\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.ProductOf("a"); got != "p" {
		t.Errorf("ProductOf = %q, want p", got)
	}
}
