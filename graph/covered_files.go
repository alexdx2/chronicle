package graph

// coveredFiles returns the files the scan has a coverage row for in a domain,
// whatever the model said about them. A file the model called type_only,
// generated or config_only is still a file the scan read: deterministic facts
// (declared clients, route declarations, config uses) stand on the file's text,
// never on the model's opinion of it. Only a failed read is not coverage.
func (g *Graph) coveredFiles(domainKey string) map[string]bool {
	out := map[string]bool{}
	rows, _ := g.store.ListCoverage(domainKey)
	for _, r := range rows {
		if r.FilePath != "" && r.Status != "failed" {
			out[r.FilePath] = true
		}
	}
	return out
}
