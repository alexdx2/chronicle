package scan

import (
	"fmt"
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/manifest"
)

// ProfileObservation describes the deterministic inputs to a profile decision.
type ProfileObservation struct {
	FilesInScope        int             `json:"files_in_scope"`
	FilesTotal          int             `json:"files_total"`
	Manifests           []string        `json:"manifests,omitempty"`
	ManifestTotal       int             `json:"manifest_total,omitempty"`
	ManifestsTruncated  bool            `json:"manifests_truncated,omitempty"`
	ManifestFingerprint string          `json:"manifest_fingerprint,omitempty"`
	Technologies        []Technology    `json:"technologies,omitempty"`
	Domains             []ProfileDomain `json:"domains,omitempty"`
	// PackFiles and CoreOnlyFiles: see ProfileFile; measured over FilesInScope
	// when the proposal is made, nil when not measured.
	PackFiles     []PackFileCount `json:"pack_files,omitempty"`
	CoreOnlyFiles *int            `json:"core_only_files,omitempty"`
}

type ProfileDomain struct {
	Key   string `json:"key"`
	Scope Scope  `json:"scope"`
}

func (st *profileStage) observation(manPath string) (ProfileObservation, error) {
	out := ProfileObservation{
		FilesTotal: len(st.inv.Files), Manifests: st.inv.Manifests,
		Technologies: st.seed.Technologies,
	}
	m, err := manifest.LoadFile(manPath)
	if err != nil {
		return out, err
	}
	var files []string
	for _, f := range st.inv.Files {
		if !st.inv.skipped[f.Path] {
			files = append(files, f.Path)
		}
	}
	out.measureScope(m, files)
	return out, nil
}

// ObserveSnapshotProfile describes the scope and deterministic baseline of a
// previously stored snapshot. read returns the bounded text of a manifest.
func ObserveSnapshotProfile(m *manifest.Manifest, files []string, total int, report deps.Report, read func(string) string) ProfileObservation {
	_, tech, _ := classifyPaths(files, read)
	out := ProfileObservation{FilesTotal: total, Technologies: SeedProfile(SeedResult{Tech: tech}, report).Technologies}
	for _, p := range files {
		if deps.IsManifest(p) {
			out.Manifests = append(out.Manifests, p)
		}
	}
	out.measureScope(m, files)
	return out
}

func (out *ProfileObservation) measureScope(m *manifest.Manifest, files []string) {
	out.FilesInScope = len(scopedFiles(m, files))
	scopes := make(map[string]*manifest.ScanConfig, len(m.Domains))
	for _, d := range m.Domains {
		cfg, _ := m.ScanConfigFor(d.DomainKey())
		if cfg == nil {
			cfg = &manifest.ScanConfig{}
		}
		scopes[d.Key] = cfg
		out.Domains = append(out.Domains, ProfileDomain{Key: d.Key, Scope: scopeOf(cfg)})
	}
}

// scopedFiles are the files of files that the manifest's domains scan.
func scopedFiles(m *manifest.Manifest, files []string) []string {
	scopes := make(map[string]*manifest.ScanConfig, len(m.Domains))
	for _, d := range m.Domains {
		cfg, _ := m.ScanConfigFor(d.DomainKey())
		if cfg == nil {
			cfg = &manifest.ScanConfig{}
		}
		scopes[d.Key] = cfg
	}
	var out []string
	for _, file := range files {
		var cfg *manifest.ScanConfig
		if len(scopes) == 1 {
			cfg = scopes[m.Domains[0].Key]
		} else {
			cfg = scopes[m.DomainForFile(file)]
		}
		if cfg != nil && graph.InScope(file, cfg) {
			out = append(out, file)
		}
	}
	return out
}

// ValidateProfileGlobs checks globs using the same segment syntax as the scan.
func ValidateProfileGlobs(scope Scope) error {
	const maxGlobBytes, maxGlobSegments = 4096, 128
	for _, rules := range [][]ScopeRule{scope.Include, scope.Exclude, scope.Tests} {
		for _, rule := range rules {
			if rule.Glob == "" || path.IsAbs(rule.Glob) || strings.ContainsRune(rule.Glob, 0) {
				return fmt.Errorf("glob %q: expected a repository-relative glob", rule.Glob)
			}
			if len(rule.Glob) > maxGlobBytes || strings.Count(rule.Glob, "/") >= maxGlobSegments {
				return fmt.Errorf("glob exceeds %d bytes or %d segments", maxGlobBytes, maxGlobSegments)
			}
			for part := range strings.SplitSeq(rule.Glob, "/") {
				if part == ".." {
					return fmt.Errorf("glob %q: parent traversal is invalid", rule.Glob)
				}
			}
			if _, err := path.Match(rule.Glob, ""); err != nil {
				return fmt.Errorf("glob %q: %w", rule.Glob, err)
			}
		}
	}
	return nil
}
