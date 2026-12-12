package graph

import (
	"github.com/alexdx2/chronicle-core/manifest"
)

// RetireDomainAliases heals a graph that holds nodes under a display name used as a domain key: an older scan
// stamped them with DomainEntry.Name where the key was meant, so one repository's graph stood in two
// domains and client calls resolved in one while the servers they call lived in the other. Everything such a
// name-domain holds is retired; the nodes under the key (written by the scan in progress) take over. A
// name that is another domain's key is no alias and is left alone. Returns the nodes retired.
func (g *Graph) RetireDomainAliases(m *manifest.Manifest, domainKey string) (int64, error) {
	if m == nil {
		return 0, nil
	}
	var rev int64
	if r, err := g.store.LatestRevisionAnyDomain(); err == nil && r != nil {
		rev = r.RevisionID
	}
	var total int64
	for _, alias := range m.DomainAliases(domainKey) {
		_, n, err := g.store.RetireDomain(alias, rev)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}
