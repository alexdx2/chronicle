package review

import "testing"

func TestEndpointName(t *testing.T) {
	for key, want := range map[string]string{
		"contract:endpoint:shop:get:/orders/:id": "GET /orders/:id",
		"contract:endpoint:shop:get:":            "",
		"code:controller:shop:orders":            "",
	} {
		if got := endpointName(key); got != want {
			t.Errorf("endpointName(%q) = %q, want %q", key, got, want)
		}
	}
}
