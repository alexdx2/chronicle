package e2e

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/store"
)

// The endpoints of another repository's service that a client file calls.
const (
	extEpPrices    = "contract:endpoint:tom-and-jerry:get-pricing-api:/prices"
	extEpQuotes    = "contract:endpoint:tom-and-jerry:get-pricing-api:/quotes"
	extCallsPrices = tomClientKey + "->" + extEpPrices + ":CALLS_ENDPOINT"
	extCallsQuotes = tomClientKey + "->" + extEpQuotes + ":CALLS_ENDPOINT"
	extSystem      = "service:external_system:tom-and-jerry:pricing-api"
	extCallsSvc    = tomClientKey + "->" + extSystem + ":CALLS_SERVICE"
)

// externalCallsStand is the fixture whose tom client also calls two endpoints
// of pricing-api, a service this repository does not hold, with one full scan
// behind it.
func externalCallsStand(t *testing.T) *updateStand {
	t.Helper()
	s := newUpdateStand(t)
	s.edit(tomClientFile, func(src string) string {
		i := strings.LastIndex(src, "}")
		return src[:i] + "\n  async getPrices() {\n    return (await fetch('http://pricing-api:4000/prices')).json();\n  }\n" +
			"\n  async getQuotes() {\n    return (await fetch('http://pricing-api:4000/quotes')).json();\n  }\n}\n"
	})
	a := s.answer(tomClientFile)
	a["facts"] = append(a["facts"].([]any),
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://pricing-api:4000/prices"},
		map[string]any{"kind": "http_call", "method": "GET", "target": "http://pricing-api:4000/quotes"})
	s.setAnswer(tomClientFile, a)
	s.commit("two calls to pricing-api")
	s.fullScan()
	return s
}

// nodeStatus is the status of a node, "" when there is none.
func (s *updateStand) nodeStatus(key string) string {
	s.t.Helper()
	nodes, err := s.st.ListNodes(store.NodeFilter{Domain: tjDomain})
	if err != nil {
		s.t.Fatal(err)
	}
	for _, n := range nodes {
		if n.NodeKey == key {
			return n.Status
		}
	}
	return ""
}

func nodeLive(status string) bool { return status == "active" || status == "external" }

// One of two calls to another repository's service is removed from a file that
// still exists: the endpoint edge of that call goes, and the boundary endpoint
// nothing calls any more goes with it. The other call is untouched.
func TestUpdatePaths_RemovedCallRetiresItsEndpointEdge(t *testing.T) {
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := externalCallsStand(t)
			before := s.active()
			for _, k := range []string{extCallsPrices, extCallsQuotes, extCallsSvc, tomCallsStatus} {
				if !before.edges[k] {
					t.Fatalf("base scan has no active edge %s", k)
				}
			}
			for _, k := range []string{extEpPrices, extEpQuotes} {
				if !nodeLive(s.nodeStatus(k)) {
					t.Fatalf("base scan has no live endpoint %s (status %q)", k, s.nodeStatus(k))
				}
			}

			s.edit(tomClientFile, func(src string) string {
				return strings.Replace(src, "\n  async getQuotes() {\n    return (await fetch('http://pricing-api:4000/quotes')).json();\n  }\n", "", 1)
			})
			a := s.answer(tomClientFile)
			var kept []any
			for _, f := range a["facts"].([]any) {
				if f.(map[string]any)["target"] != "http://pricing-api:4000/quotes" {
					kept = append(kept, f)
				}
			}
			a["facts"] = kept
			s.setAnswer(tomClientFile, a)
			s.commit("remove the quotes call")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}

			after := s.active()
			mustChange(t, before, after, nil, nil, nil, []string{extCallsQuotes})
			if st := s.nodeStatus(extEpQuotes); nodeLive(st) {
				t.Errorf("endpoint %s is still %s: nothing calls it", extEpQuotes, st)
			}
			if st := s.nodeStatus(extEpPrices); !nodeLive(st) {
				t.Errorf("endpoint %s is %s: its call is still in the file", extEpPrices, st)
			}
			verifyJournal(t, s.g)

			// The call written back brings its edge and its endpoint back.
			s.edit(tomClientFile, func(src string) string {
				i := strings.LastIndex(src, "}")
				return src[:i] + "\n  async getQuotes() {\n    return (await fetch('http://pricing-api:4000/quotes')).json();\n  }\n}\n"
			})
			a["facts"] = append(kept, map[string]any{"kind": "http_call", "method": "GET", "target": "http://pricing-api:4000/quotes"})
			s.setAnswer(tomClientFile, a)
			s.commit("the quotes call is back")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			mustChange(t, before, s.active(), nil, nil, nil, nil)
			if st := s.nodeStatus(extEpQuotes); !nodeLive(st) {
				t.Errorf("endpoint %s is %s after its call came back", extEpQuotes, st)
			}
			verifyJournal(t, s.g)
		})
	}
}

// The file that made the calls is deleted: every edge of its calls goes, the
// endpoint edges written by the post-pass included, and the boundary endpoints
// with them.
func TestUpdatePaths_DeletedFileRetiresItsExternalEndpointEdges(t *testing.T) {
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := externalCallsStand(t)
			before := s.active()
			gitIn(s.t, s.root, "rm", "-q", tomClientFile)
			s.commit("delete the client")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			// The file's own node goes with them, and the edges that touch it.
			lost := []string{extCallsPrices, extCallsQuotes, extCallsSvc, tomCallsStatus, tomCallsSvc, tomBinds,
				"code:module:tom-and-jerry:arena-api/src/arena/arena-module->" + tomClientKey + ":CONTAINS",
				"code:provider:tom-and-jerry:arena-api/src/arena/arena-service->" + tomClientKey + ":INJECTS"}
			for _, flow := range []string{"get:/arena/history", "get:/arena/score", "post:/arena/attack", "post:/arena/trap", "ws:/watch-battle"} {
				lost = append(lost, "flow:use_case:tom-and-jerry:"+flow+"->"+tomClientKey+":REQUIRES")
			}
			mustChange(t, before, s.active(),
				nil, []string{extSystem, tomClientKey},
				nil, lost)
			for _, k := range []string{extEpPrices, extEpQuotes} {
				if st := s.nodeStatus(k); nodeLive(st) {
					t.Errorf("endpoint %s is still %s", k, st)
				}
			}
			verifyJournal(t, s.g)
		})
	}
}
