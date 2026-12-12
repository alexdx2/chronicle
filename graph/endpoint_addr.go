package graph

import (
	"encoding/json"
	"strings"
)

// The record of an endpoint (address contract v1, role "endpoint"): what the
// route site says about its own path and what the layers in front of it add,
// kept as fields on the first evidence row of EXPOSES_ENDPOINT (the `addr` key
// of the row's assertion), so that a re-read of the file retracts it with the
// row. A field nobody knows is absent; an empty string is a value.

// openPiece is a piece of the path in front of a route site that nobody could
// resolve: the layer that holds it, the expression as written, and where.
type openPiece struct {
	Code string // the W13-BASE-* ledger code of the place
	Text string // the expression as written (or the sentence for an ambiguity)
	File string
	Line int
}

// EndpointAddr is the record of one endpoint.
type EndpointAddr struct {
	DeclaredPath string  // the path written at the route site, parameters as {}
	BasePath     *string // nil = nothing known about the layers; "" = known, and they add nothing
	BaseComplete *bool   // nil = nothing known (no layer was read); true = at least one layer was read and every piece resolved
}

// recordSegs writes segments as a record path: a leading slash, a parameter
// segment as {}.
func recordSegs(segs []string) string {
	return recordPath("/" + strings.Join(segs, "/"))
}

// newEndpointAddr is THE function that makes the record of an endpoint the
// composer put together: local is the site's own path, base is everything the
// layers put in front of it (unit prefixes, mounts, scope prefixes) as far as
// resolved, open the pieces nobody resolved.
func newEndpointAddr(local, base []string, open []openPiece) EndpointAddr {
	b := ""
	if len(base) > 0 {
		b = recordSegs(base)
	}
	complete := len(open) == 0
	return EndpointAddr{DeclaredPath: recordSegs(local), BasePath: &b, BaseComplete: &complete}
}

// unseenLayersAddr is the record of a composed endpoint in front of which the
// engine read no layer at all: no mount, no prefix of its scope, no unit
// prefix. A scope with no incoming mount is a root only by the absence of a
// mount the engine could read (a router handed to a call it does not read is
// mounted all the same), and absence is not knowledge: the record says the
// site's own path and nothing about the layers. A mount that was read and
// adds no path is a layer, and is not this case.
func unseenLayersAddr(local []string) EndpointAddr {
	return EndpointAddr{DeclaredPath: recordSegs(local)}
}

// declaredOnlyAddr is the record of an endpoint that did not pass through the
// composer (a documented route, a gateway route, a file outside the route
// engine): its path is what the document says, and nothing is known of layers.
func declaredOnlyAddr(path string) EndpointAddr {
	return EndpointAddr{DeclaredPath: recordPath(path)}
}

// record is the JSON object written under `addr`.
func (a EndpointAddr) record(method string) map[string]any {
	m := map[string]any{"v": 1, "role": "endpoint"}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
	}
	m["method"] = method
	if a.DeclaredPath != "" {
		m["declared_path"] = a.DeclaredPath
	}
	if a.BasePath != nil {
		m["base_path"] = *a.BasePath
	}
	if a.BaseComplete != nil {
		m["base_complete"] = *a.BaseComplete
	}
	return m
}

// withAddr puts the record under the `addr` key of an assertion.
func withAddr(assertion json.RawMessage, rec map[string]any) json.RawMessage {
	var m map[string]any
	if err := json.Unmarshal(assertion, &m); err != nil || m == nil {
		return assertion
	}
	m["addr"] = rec
	out, err := json.Marshal(m)
	if err != nil {
		return assertion
	}
	return out
}

// uniqueOpen drops repeated pieces, keeping the order.
func uniqueOpen(in []openPiece) []openPiece {
	seen := map[openPiece]bool{}
	var out []openPiece
	for _, p := range in {
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// incomplete is the record with its front part marked as not followed to the end.
func (a EndpointAddr) incomplete() EndpointAddr {
	if a.BaseComplete != nil {
		f := false
		a.BaseComplete = &f
	}
	return a
}

// addrAt is the record at an index, nil when there is none.
func addrAt(list []EndpointAddr, i int) *EndpointAddr {
	if i < 0 || i >= len(list) {
		return nil
	}
	a := list[i]
	return &a
}

// withDerived records on an assertion what the row was derived from, so a later resolve can withdraw it when
// that changes (a code-first GraphQL field whose builder is imported from another file).
func withDerived(assertion json.RawMessage, reason string) json.RawMessage {
	var m map[string]any
	if err := json.Unmarshal(assertion, &m); err != nil || m == nil {
		return assertion
	}
	m["derived"] = reason
	out, err := json.Marshal(m)
	if err != nil {
		return assertion
	}
	return out
}
