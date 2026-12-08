package graph

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Claims against composed routes (spec W8 B7).

// extraSegments lists the leading literal segments the claim has and the composed path lacks, when the
// composed path is a strict tail of the claim's (parameter spellings compared as one).
func extraSegments(claim, composed string) ([]string, bool) {
	cs, ps := routeSegs(claim), routeSegs(composed)
	if len(ps) >= len(cs) || !segsHaveSuffix(cs, ps) {
		return nil, false
	}
	raw := splitRoute(claim)
	extra := raw[:len(raw)-len(ps)]
	for _, s := range extra {
		if routeSeg(s) == ":" || strings.ContainsAny(s, "{}<>:*") {
			return nil, false // a parameter is no literal segment
		}
	}
	return extra, len(extra) > 0
}

// segLine finds the first live line of a file that holds seg as a segment of a path: a string literal that
// starts with `/` (an import path, an identifier or a comment shows no segment), or, in a file that is no
// code (a configuration document), a `/`-led path value.
func segLine(f *lexis.File, seg string) (int, string) {
	if f == nil || f.Src == nil {
		return 0, ""
	}
	if f.Known() {
		imports := map[int]string{}
		for _, im := range f.Imports {
			imports[im.Line] = im.Path
		}
		best := 0
		for _, s := range f.Strs {
			v := s.Value()
			if !strings.HasPrefix(v, "/") || imports[s.Line] == v || (best != 0 && s.Line >= best) {
				continue
			}
			for _, part := range strings.Split(v, "/") {
				if part == seg {
					best = s.Line
					break
				}
			}
		}
		if best > 0 {
			return best, f.LineText(best)
		}
		return 0, ""
	}
	re := regexp.MustCompile("(?:^|[^.\\w-])(?:/[^/\\s\"'`]+)*/" + regexp.QuoteMeta(seg) + "(?:$|[/\\s\"'`?{:}\\])])")
	masked := f.MaskedBytes()
	for line := 1; ; line++ {
		a := f.LineStartOffset(line)
		if a < 0 {
			return 0, ""
		}
		b := f.LineEnd(line)
		if b > len(masked) {
			b = len(masked)
		}
		if a < b && re.Match(masked[a:b]) {
			return line, f.LineText(line)
		}
	}
}

// claimExtends decides whether the model's path stands over the composed one (C1): every segment the
// claim has in front of the composed path is a literal segment the claim's file, a file on the mount chain
// or a configuration document of the unit writes. It returns the evidence rows of those segments.
func (g *Graph) claimExtends(comp *routeComposer, claimFile, claim, composed string, chain []PrefixSite) ([]PrefixSite, bool) {
	extra, ok := extraSegments(claim, composed)
	if !ok || comp == nil || comp.res == nil || comp.res.Load == nil {
		return nil, false
	}
	files := []string{claimFile}
	for _, s := range chain {
		files = append(files, s.File)
	}
	if c := g.domainConfig; c != nil {
		if chosen, _ := c.choosePrefixes(claimFile); len(chosen) > 0 {
			for _, rp := range chosen {
				for _, s := range rp.Sites {
					files = append(files, s.File)
				}
			}
		}
	}
	var ev []PrefixSite
	for _, seg := range extra {
		found := false
		seen := map[string]bool{}
		for _, fp := range files {
			if fp == "" || seen[fp] {
				continue
			}
			seen[fp] = true
			if line, text := segLine(comp.res.Load(fp), seg); line > 0 {
				ev = append(ev, PrefixSite{File: fp, Line: line, Text: text})
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	return ev, true
}
