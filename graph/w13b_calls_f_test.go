package graph

import (
	"testing"
)

// W13b, found on the held-out fleet: a file that calls one wrapper many times, several of the calls through the
// same environment variable. Every call stands on its own line; a claim that names the variable and the path is
// about the line that holds both.

const w13fProbe = `package Deploy::HttpProbe;
use HTTP::Tiny;

sub probe_get {
    my ($base_url, $path) = @_;
    my $http = HTTP::Tiny->new(timeout => 3);
    return $http->get($base_url . $path);
}

1;
`

const w13fTable = `package Deploy::RouteTable;
use Deploy::HttpProbe;

sub fleet_health {
    Deploy::HttpProbe::probe_get($ENV{RESERVATIONS_API_URL}, '/healthz');
    Deploy::HttpProbe::probe_get($ENV{RESERVATIONS_API_URL}, '/readyz');
    Deploy::HttpProbe::probe_get($ENV{RESERVATIONS_API_URL}, '/tariffs');
    Deploy::HttpProbe::probe_get($ENV{BILLING_SERVICE_URL}, '/readyz');
    Deploy::HttpProbe::probe_get($ENV{COMMS_API_URL}, '/healthz');
    return 1;
}

1;
`

func TestW13f_CallsThroughOneNameStandOnTheirOwnLines(t *testing.T) {
	cfg := w13Cfg(t, map[string]string{"lib/Deploy/HttpProbe.pm": w13fProbe, "lib/Deploy/RouteTable.pm": w13fTable})
	claim := func(target string) Fact {
		return Fact{Kind: "http_call", FromType: "module", Target: target, Method: "GET"}
	}
	_, s, _ := resolveFiles(t, cfg, srcFacts{"lib/Deploy/RouteTable.pm", []Fact{
		claim("RESERVATIONS_API_URL/healthz"), claim("RESERVATIONS_API_URL/readyz"), claim("RESERVATIONS_API_URL/tariffs"),
		claim("BILLING_SERVICE_URL/readyz"), claim("COMMS_API_URL/healthz"),
	}})
	want := map[string]int{
		"RESERVATIONS_API_URL /healthz": 5, "RESERVATIONS_API_URL /readyz": 6, "RESERVATIONS_API_URL /tariffs": 7,
		"BILLING_SERVICE_URL /readyz": 8, "COMMS_API_URL /healthz": 9,
	}
	got := map[string]int{}
	for _, r := range w13Rows(t, s) {
		if r.edgeType != "CALLS_ENDPOINT" {
			continue
		}
		a := r.addr()
		via := w13Via(t, a)
		if len(via) != 1 {
			t.Errorf("via of %s = %v", r.to, via)
			continue
		}
		name, _ := via[0]["name"].(string)
		path, _ := a["code_path"].(string)
		got[name+" "+path] = r.line
	}
	for k, line := range want {
		if got[k] != line {
			t.Errorf("%s stands at line %d, want %d (rows %v)", k, got[k], line, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
}
