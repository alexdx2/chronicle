package addrname

import "testing"

func TestInternalHostName(t *testing.T) {
	cases := []struct {
		host string
		name string
		ok   bool
	}{
		{"orders.shop.svc.cluster.local", "orders", true},
		{"orders.staging.internal", "orders", true},
		{"orders.internal", "orders", true},
		{"Orders.Internal", "orders", true},
		{"api.partner.example", "", false},
		{"orders", "", false},
		{"{{ .Release.Name }}.shop.svc.cluster.local", "", false},
		{"${ORDERS_HOST}.internal", "", false},
		{".internal", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		name, ok := InternalHostName(c.host)
		if name != c.name || ok != c.ok {
			t.Errorf("InternalHostName(%q) = %q, %v; want %q, %v", c.host, name, ok, c.name, c.ok)
		}
	}
}
