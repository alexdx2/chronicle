// Package addrname reads the names a deployment gives its units out of the hosts
// of addresses. It is the one reader of cluster-internal host names: the scan
// (a binding's target), the resolver (a host a call writes in full) and the
// federation layer (another Go module, which cannot import internal/lexicon)
// all ask it. It is a package of its own, and not part of graph/, so that a
// caller needs nothing of the graph engine to read a host: it imports the
// lexicon row `deploy_env_forms.internal_suffixes` and the standard library.
package addrname

import (
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// InternalSuffix is the cluster-internal suffix (a row of the lexicon's
// deploy_env_forms.internal_suffixes) the host ends in, "" when it ends in none.
func InternalSuffix(host string) string {
	return lexicon.Default().InternalHostSuffix(host)
}

// InternalHostName is the name a host inside the cluster gives a unit: its first
// label once the internal suffix is cut off (`orders.shop.svc.cluster.local`,
// `orders.staging.internal` and `orders.internal` name `orders`). ok is false for
// a host that ends in no internal suffix (a public host, a bare name), for a host
// with nothing left of its name, and for a name that still holds a template piece.
func InternalHostName(host string) (name string, ok bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	suf := InternalSuffix(host)
	if suf == "" {
		return "", false
	}
	name = strings.TrimSuffix(host, suf)
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	if name == "" || strings.ContainsAny(name, "{$}") {
		return "", false
	}
	return name, true
}
