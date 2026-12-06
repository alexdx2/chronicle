package headless

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/graph/prompts"
	"github.com/alexdx2/chronicle-core/llm"
)

// techExts lists the file extensions a built-in tech pack is about. A pack that
// is not listed (a project pack, kafka) applies to every file: messaging code
// is written in any language, and a custom pack is the project's own call.
var techExts = map[string][]string{
	"typescript": {".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"},
	"nestjs":     {".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"},
	"graphql":    {".ts", ".tsx", ".js", ".jsx", ".graphql", ".gql"},
	"prisma":     {".prisma", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"},
	"dotnet":     {".cs", ".csproj", ".fs", ".vb", ".cshtml", ".razor", ".sln", ".props", ".config"},
}

// techForFile keeps the manifest technologies that can matter for one file, so
// a Go file is not sent the NestJS and Prisma rules (~3k tokens per request).
// A tech with a catalog pack matches by the pack's Match extensions (none =
// every file); built-in packs keep the curated techExts table, whose lists are
// wider than the extensions their Match prose happens to name.
func techForFile(path string, tech []string, cat *prompts.Catalog) []string {
	ext := strings.ToLower(filepath.Ext(path))
	out := make([]string, 0, len(tech))
	for _, t := range tech {
		key := strings.ToLower(t)
		p, ok := catGet(cat, key)
		exts := packExtensions(key, p, ok)
		if len(exts) == 0 {
			out = append(out, t)
			continue
		}
		for _, e := range exts {
			if e == ext {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

func packExtensions(id string, p prompts.CatalogPack, found bool) []string {
	legacy, hasLegacy := techExts[id]
	if found && (p.Structured || !(p.Source == prompts.SourceBuiltin && hasLegacy)) {
		return p.Exts
	}
	return legacy
}

// PackMatcher is the versioned file selection used by a snapshot's prompt
// pack. Persisting the selector lets later checks measure the correct version
// after the registry or built-in catalog changes.
type PackMatcher struct {
	prompts.PackRef
	Exts     []string             `json:"exts,omitempty"`
	Always   []string             `json:"always,omitempty"`
	Contains []string             `json:"contains,omitempty"`
	V2       *prompts.PackMatchV2 `json:"v2,omitempty"`
}

func packMatcher(p prompts.CatalogPack) PackMatcher {
	m := PackMatcher{
		PackRef: prompts.PackRef{ID: p.ID, Version: p.Version},
		Exts:    packExtensions(p.ID, p, true), Always: p.Always, Contains: p.Contains,
	}
	if p.SpecSelects && p.SpecV2 != nil {
		match := &p.SpecV2.Match
		if len(match.Globs)+len(match.Basenames)+len(match.Imports)+len(match.Manifests) > 0 {
			m.V2 = match
		}
	}
	return m
}

// Matches applies the same path and content selection as the extraction prompt.
func (m PackMatcher) Matches(path string, content []byte) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return (len(m.Exts) == 0 || slices.Contains(m.Exts, ext)) && m.matchesContent(path, ext, content)
}

func (m PackMatcher) matchesContent(path, ext string, content []byte) bool {
	if m.V2 != nil {
		spec := prompts.PackSpecV2{Match: *m.V2}
		return spec.MatchContent(path, content)
	}
	if len(m.Contains) == 0 || slices.Contains(m.Always, ext) {
		return true
	}
	for _, tok := range m.Contains {
		if bytes.Contains(content, []byte(tok)) {
			return true
		}
	}
	return false
}

// PackMatchers returns the selectors of the packs available to this guide.
func (s *GuideSet) PackMatchers() []PackMatcher {
	packs := s.cat.ForTech(s.tech)
	out := make([]PackMatcher, 0, len(packs))
	for _, p := range packs {
		out = append(out, packMatcher(p))
	}
	return out
}

func catGet(cat *prompts.Catalog, id string) (prompts.CatalogPack, bool) {
	if cat == nil {
		return prompts.CatalogPack{}, false
	}
	return cat.Get(id)
}

type guideEntry struct {
	guide string
	packs []prompts.PackRef
}

// GuideSet renders the extraction guide per file, memoised by the technology
// set it resolves to (a repo has a handful of distinct sets, not one per file).
type GuideSet struct {
	g    *graph.Graph
	tech []string
	cat  *prompts.Catalog
	mu   sync.Mutex
	memo map[string]guideEntry
}

func newGuideSet(g *graph.Graph, tech []string, cat *prompts.Catalog) *GuideSet {
	return &GuideSet{g: g, tech: tech, cat: cat, memo: map[string]guideEntry{}}
}

// NewGuide builds the per-file guide set for a catalog and the technologies of
// a domain. It has no graph, so the agent-path guide override never applies.
func NewGuide(cat *prompts.Catalog, tech []string) *GuideSet {
	return newGuideSet(nil, tech, cat)
}

// For returns the guide for one file and the pack versions it contains,
// chosen by file extension only. It is content independent on purpose: the
// coverage version of a file is derived from it, so the version names the
// POTENTIAL pack set (every pack that could apply by extension). The prompt
// itself is built with ForContent, which narrows that set to the packs
// actually relevant to the file's content.
func (s *GuideSet) For(path string) (string, []prompts.PackRef) {
	return s.guideFor(techForFile(path, s.tech, s.cat))
}

// ForContent returns the guide for one file with its content known. A pack
// with match-line tokens (CatalogPack.Contains) is attached only if the
// content contains one of them (byte-wise, case-sensitive, as written); a
// file with the pack's primary extension always gets it, and a pack without
// tokens keeps the extension rule of For. The prompt carries these packs; the
// coverage version is still computed from For (the potential set).
func (s *GuideSet) ForContent(path string, content []byte) (string, []prompts.PackRef) {
	t := techForFile(path, s.tech, s.cat)
	ext := strings.ToLower(filepath.Ext(path))
	kept := make([]string, 0, len(t))
	for _, id := range t {
		p, ok := catGet(s.cat, strings.ToLower(id))
		if !ok {
			kept = append(kept, id)
			continue
		}
		if packMatcher(p).matchesContent(path, ext, content) {
			kept = append(kept, id)
		}
	}
	return s.guideFor(kept)
}

func (s *GuideSet) guideFor(t []string) (string, []prompts.PackRef) {
	key := strings.Join(t, ",")
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.memo[key]; ok {
		return v.guide, v.packs
	}
	guide, packs := graph.ExtractionGuideFrom(s.cat, t...)
	if s.g != nil {
		// Agent-path setting override, as today.
		if custom, err := s.g.Store().GetSetting("guide_fact_schema"); err == nil && custom != "" {
			guide, packs = custom, nil
		}
	}
	s.memo[key] = guideEntry{guide, packs}
	return guide, packs
}

const (
	// charsPerToken is deliberately pessimistic: code with long identifiers
	// and the JSON candidate list tokenise at 2.5-3.5 chars per token, and an
	// underestimate silently truncates the prompt from the front.
	charsPerToken = 3
	// outputReserve is the share of the window kept for the model's answer.
	// Observed answers are under 2k tokens; the window also holds them.
	outputReserve = 2048
	// minChunkBytes stops chunking when the system prompt alone nearly fills
	// the window: a model that small cannot do this job.
	minChunkBytes = 2048
	// partLabelReserve covers the "(part i of n ...)" line added to chunked prompts.
	partLabelReserve = 192
)

// fileBudget returns how many bytes of file content fit in one request for a
// backend with a hard token window, after the fixed part of the prompt. Zero
// window means no hard limit (cloud models).
func fileBudget(window int, req llm.Request) int {
	if window <= 0 {
		return 0
	}
	if room := windowRoom(window, req); room >= minChunkBytes {
		return room
	}
	return minChunkBytes
}

// windowRoom is the bytes of file content the window leaves after the fixed
// part of the request and the answer reserve. It is negative when the fixed
// part alone does not fit.
func windowRoom(window int, req llm.Request) int {
	fixed := (len(req.System) + len(req.User) + partLabelReserve) / charsPerToken
	return (window - outputReserve - fixed) * charsPerToken
}

// ErrCodePromptExceedsWindow starts the text of a window overflow: the fixed
// prompt leaves less room than minChunkBytes, so the floor in fileBudget lets
// an oversized request go out and the runtime may cut it at the front.
const ErrCodePromptExceedsWindow = "prompt_exceeds_window"

// windowOverflow says, in a line an operator can act on, that the fixed prompt
// leaves no room for the minimum chunk. Empty when it does.
func windowOverflow(window int, req llm.Request, packs []prompts.PackRef) string {
	if window <= 0 {
		return ""
	}
	room := windowRoom(window, req)
	if room >= minChunkBytes {
		return ""
	}
	ids := make([]string, 0, len(packs))
	for _, p := range packs {
		ids = append(ids, p.ID)
	}
	list := "none"
	if len(ids) > 0 {
		list = strings.Join(ids, ",")
	}
	return fmt.Sprintf("%s: window %d tokens, answer reserve %d, fixed prompt about %d tokens (system %d chars, user %d chars, packs: %s) leaves %d bytes for the file, under the %d-byte minimum; the request goes out oversized and may be cut at the front",
		ErrCodePromptExceedsWindow, window, outputReserve, (len(req.System)+len(req.User)+partLabelReserve)/charsPerToken,
		len(req.System), len(req.User), list, max(room, 0), minChunkBytes)
}

// splitLines cuts content into pieces of at most max bytes at line boundaries.
// A single line longer than max is cut on a UTF-8 boundary.
func splitLines(content []byte, max int) [][]byte {
	if max <= 0 || len(content) <= max {
		return [][]byte{content}
	}
	var out [][]byte
	for len(content) > 0 {
		if len(content) <= max {
			out = append(out, content)
			break
		}
		cut := bytes.LastIndexByte(content[:max], '\n') + 1
		if cut <= 0 {
			cut = max
			for cut > 0 && cut < len(content) && content[cut]&0xC0 == 0x80 {
				cut--
			}
			if cut == 0 {
				cut = max
			}
		}
		out = append(out, content[:cut])
		content = content[cut:]
	}
	return out
}

// mergeAnswers folds the answers for the chunks of one file into one. Facts are
// concatenated without exact duplicates; the file is "extracted" if any chunk
// extracted something, otherwise the first chunk's status stands.
func mergeAnswers(parts []*parsedAnswer) *parsedAnswer {
	merged := &parsedAnswer{Status: parts[0].Status, FromType: parts[0].FromType}
	var facts []json.RawMessage
	seen := map[string]bool{}
	for _, p := range parts {
		if p.Status == "extracted" {
			merged.Status = "extracted"
		}
		if merged.FromType == "" {
			merged.FromType = p.FromType
		}
		var fs []json.RawMessage
		if json.Unmarshal(p.Facts, &fs) != nil {
			continue
		}
		for _, f := range fs {
			k := string(f)
			if !seen[k] {
				seen[k] = true
				facts = append(facts, f)
			}
		}
	}
	if facts == nil {
		facts = []json.RawMessage{}
	}
	merged.Facts, _ = json.Marshal(facts)
	return merged
}

// partContextLines is how many leading lines of a long file ride along with
// every part after the first, so a part sees the imports and the router prefix.
const partContextLines = 40

// partHeaderMarker opens the context block of a part after the first.
const partHeaderMarker = "(file header, for context only — do not extract from it)\n"

// partHeader returns the first partContextLines lines of the file as they are.
func partHeader(content []byte) []byte {
	n := 0
	for i, c := range content {
		if c == '\n' {
			n++
			if n == partContextLines {
				return content[:i+1]
			}
		}
	}
	return content
}

// fitHeader cuts the header to whole lines that fit max bytes (possibly none).
func fitHeader(header []byte, max int) []byte {
	if len(header) <= max {
		return header
	}
	if max <= 0 {
		return nil
	}
	cut := bytes.LastIndexByte(header[:max], '\n') + 1
	return header[:cut]
}

// partPrefix is the context block sent before the part label of a part that
// starts at byte offset off of the file: the header, cut where the part begins
// when the part starts inside it. Nothing for the first part.
func partPrefix(header []byte, off int) string {
	if off <= 0 || len(header) == 0 {
		return ""
	}
	if len(header) > off {
		header = header[:off]
	}
	return partHeaderMarker + string(header) + "\n"
}

// piece is a part of a file with the byte offset where it starts.
type piece struct {
	data []byte
	off  int
}

// piecesAt tags consecutive parts of a file, the first starting at base.
func piecesAt(parts [][]byte, base int) []piece {
	out := make([]piece, len(parts))
	for i, p := range parts {
		out[i] = piece{data: p, off: base}
		base += len(p)
	}
	return out
}
