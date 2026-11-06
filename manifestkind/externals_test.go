package manifestkind

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

func TestClassifyExternal_Order(t *testing.T) {
	cases := []struct {
		name string
		opts ExternalOpts
		want ExternalClass
	}{
		{"apiUrl", ExternalOpts{}, ExternalNoise},
		{"NotifyClient", ExternalOpts{}, ExternalNoise},
		{"PRICING_URL", ExternalOpts{}, ExternalNoise},
		{"GitHub", ExternalOpts{}, ExternalVendor},
		{"PagerDuty", ExternalOpts{}, ExternalVendor},
		{"StripeClient", ExternalOpts{}, ExternalNoise},
		{"Stripe", ExternalOpts{LocalNames: map[string]bool{"stripe": true}}, ExternalNoise},
		{"erp.acme.internal", ExternalOpts{InternalSuffixes: []string{".INTERNAL"}}, ExternalOutside},
		{"SAP", ExternalOpts{}, ExternalVendor},
		{"ERP", ExternalOpts{}, ExternalOutside},
		{"api.stripe.com", ExternalOpts{}, ExternalVendor},
		{"https://login.salesforce.com/services", ExternalOpts{}, ExternalVendor},
		{"erp.acme.internal", ExternalOpts{InternalSuffixes: []string{".internal"}}, ExternalOutside},
		{"pricing-api", ExternalOpts{}, ExternalOutside},
		{"legacy.vendor-x.com", ExternalOpts{}, ExternalUnresolved},
		{"legacy.vendor-x.com", ExternalOpts{Vendors: []string{"vendor-x"}}, ExternalVendor},
		{"10.0.0.12:5432", ExternalOpts{}, ExternalUnresolved},
		{"10.0.0.12", ExternalOpts{}, ExternalUnresolved},
		{"stripeless", ExternalOpts{}, ExternalOutside},
		{"my-app.fly.io", ExternalOpts{}, ExternalVendor},
		{"https://api.stripe.com:443/v1", ExternalOpts{}, ExternalVendor},
	}
	for i, c := range cases {
		t.Run(fmt.Sprintf("%d/%s", i, c.name), func(t *testing.T) {
			if got := ClassifyExternal(c.name, c.opts); got != c.want {
				t.Errorf("ClassifyExternal(%q) = %q, want %q", c.name, got, c.want)
			}
		})
	}
}

func TestClassifyExternal_NoiseBeatsVendor(t *testing.T) {
	cases := []struct {
		name string
		opts ExternalOpts
		want ExternalClass
	}{
		{"stripe", ExternalOpts{LocalNames: map[string]bool{"stripe": true}}, ExternalNoise},
		{"api.stripe.com", ExternalOpts{LocalNames: map[string]bool{"api.stripe.com": true}}, ExternalNoise},
		{"stripe-client", ExternalOpts{}, ExternalVendor},
	}
	for _, c := range cases {
		if got := ClassifyExternal(c.name, c.opts); got != c.want {
			t.Errorf("ClassifyExternal(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestBuiltinVendors_SortedAndLower(t *testing.T) {
	v := BuiltinVendors()
	if len(v) == 0 || !sort.StringsAreSorted(v) {
		t.Fatalf("BuiltinVendors must be non-empty and sorted: %v", v)
	}
	for _, e := range v {
		if e != strings.ToLower(e) {
			t.Errorf("vendor %q is not lower-case", e)
		}
	}
	v[0] = "mutated"
	if BuiltinVendors()[0] == "mutated" {
		t.Error("BuiltinVendors must return a copy")
	}
}
