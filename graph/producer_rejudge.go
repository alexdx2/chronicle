package graph

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/verify"
)

const (
	legacyASTExtractorID   = "chronicle-ast"
	legacyModelExtractorID = "chronicle-scan"
)

// rejudgeTestPathProducers supersedes every live chronicle-ast or chronicle-scan PUBLISHES_TOPIC row of the
// domain whose file is a test or mock path (isTestDoubleFile, the predicate of the resolve gate), whoever stated it
// and whether or not the structural phase read the file now: a C#, Java, Python or Go test file, or a TS test file
// whose parse fails, is never in the phase's extracted set. Producer rows are few, so the query is domain-wide.
func (g *Graph) rejudgeTestPathProducers(domain string, revisionID int64) (int64, error) {
	rows, err := g.store.LiveEdgeEvidenceOfDomain(domain, "PUBLISHES_TOPIC", legacyASTExtractorID, legacyModelExtractorID)
	if err != nil {
		return 0, err
	}
	byFile := map[string][]int64{}
	var files []string
	for _, r := range rows {
		if !isTestDoubleFile(r.FilePath) {
			continue
		}
		origin, who := producerRowOrigin(r.ExtractorID)
		g.note(Disposition{File: r.FilePath, Kind: "produces", Origin: origin, Stage: StagePrecision,
			Outcome: OutcomeDropped, Code: CodeProducerTestPath, Detail: who + " producer row of a test or mock file", Result: r.EdgeKey})
		if _, ok := byFile[r.FilePath]; !ok {
			files = append(files, r.FilePath)
		}
		byFile[r.FilePath] = append(byFile[r.FilePath], r.EvidenceID)
	}
	sort.Strings(files)
	var total int64
	for _, file := range files {
		n, err := g.store.SupersedeEvidenceIDs(file, byFile[file], revisionID, "producer of a test or mock file")
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// producerRowOrigin names who stated a producer row from its extractor: chronicle-scan is the model alone,
// chronicle-ast the parser (alone or corroborated by the model).
func producerRowOrigin(extractorID string) (origin, who string) {
	if extractorID == legacyModelExtractorID {
		return OriginModel, "a model"
	}
	return OriginAST, "a parser"
}

// Both ast and ast+llm once used chronicle-ast. Elsewhere than a test path (rejudgeTestPathProducers holds
// those, whoever stated them), the evidence is only withdrawn when a stored scan reading ties it
// to a parser-only fact and this structural resolve did not keep that topic.
// A restored snapshot can have producer evidence without its scan readings.
func (g *Graph) rejudgeLegacyProducers(domain, file string, keep []int64, revisionID int64) (int64, error) {
	if isTestDoubleFile(file) {
		return 0, nil
	}
	rows, err := g.store.LiveEdgeEvidenceOfFile(file, legacyASTExtractorID, "PUBLISHES_TOPIC")
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	restated := map[string]bool{}
	kept := make(map[int64]bool, len(keep))
	for _, id := range keep {
		kept[id] = true
	}
	current, err := g.store.LiveEdgeEvidenceOfFile(file, structural.ExtractorID, "PUBLISHES_TOPIC")
	if err != nil {
		return 0, err
	}
	for _, r := range current {
		if kept[r.EvidenceID] {
			restated[canonChannelName(r.ToNodeName)] = true
		}
	}
	type provenance struct {
		blob       string
		from, last int64
	}
	readings := map[provenance][]Fact{}
	var drop []int64
	for _, r := range rows {
		if store.DomainFromNodeKey(r.ToNodeKey) != domain {
			continue
		}
		code, detail := "", ""
		if !restated[canonChannelName(r.ToNodeName)] {
			p := provenance{r.BlobSHA, r.ValidFromRevisionID, r.LastVerifiedRevisionID}
			facts, loaded := readings[p]
			if !loaded {
				stored, err := g.store.ScanFactsForEvidence(domain, file, r)
				if err != nil {
					return 0, err
				}
				for _, raw := range stored {
					var reading []Fact
					if json.Unmarshal([]byte(raw), &reading) == nil {
						facts = append(facts, reading...)
					}
				}
				readings[p] = facts
			}
			if parserOnlyProducerRow(r, facts) {
				code, detail = CodeProducerNotRestated, "the current structural resolve did not restate "+r.ToNodeName
			}
		}
		if code == "" {
			continue
		}
		drop = append(drop, r.EvidenceID)
		origin, _ := producerRowOrigin(r.ExtractorID)
		g.note(Disposition{File: file, Kind: "produces", Origin: origin, Stage: StagePrecision,
			Outcome: OutcomeDropped, Code: code, Detail: detail, Result: r.EdgeKey})
	}
	return g.store.SupersedeEvidenceIDs(file, drop, revisionID, "parser producer re-judged under the current rules pack")
}

func parserOnlyProducerRow(row store.EdgeEvidenceOfFile, facts []Fact) bool {
	var assertion verify.TextAssertion
	_ = json.Unmarshal([]byte(row.Assertion), &assertion)
	parserOnly := false
	for _, fact := range facts {
		if fact.Kind != "produces" || fact.To == "" {
			continue
		}
		channel := canonChannelName(fact.To)
		if channel != canonChannelName(row.ToNodeName) &&
			(assertion.Substring == "" || channelEvidence(fact, fact.To) != assertion.Substring) {
			continue
		}
		switch fact.Origin {
		case OriginAST:
			parserOnly = true
		case "ast+llm":
			return false
		}
	}
	return parserOnly
}

// rejudgeLocalPushProducers supersedes every live chronicle-scan or chronicle-ast PUBLISHES_TOPIC row of the
// domain, on a .cs or a JS/TS file, that the one channel rule (judgeFactChannel, round 3f items 66-67) now calls
// a local push: a restored snapshot built by an earlier binary holds hub pushes as topics until each file is
// extracted again. The rule reads the row's file at the commit (the run's reader; its imports) and the fact the
// row's stored reading states (transport, method); a row with no stored reading is judged as a plain produces
// fact whose method is read off the evidence text. It only ever supersedes: a row the rule keeps is untouched
// and a superseded row is never reopened, so a second run changes nothing.
func (g *Graph) rejudgeLocalPushProducers(domain string, revisionID int64, read func(string) ([]byte, error)) (int64, error) {
	rows, err := g.store.LiveEdgeEvidenceOfDomain(domain, "PUBLISHES_TOPIC", legacyASTExtractorID, legacyModelExtractorID)
	if err != nil {
		return 0, err
	}
	byFile := map[string][]int64{}
	var files []string
	type fileImports struct {
		specs []string
		ok    bool
	}
	sources := map[string]fileImports{}
	type provenance struct {
		blob       string
		from, last int64
		file       string
	}
	readings := map[provenance][]Fact{}
	for _, r := range rows {
		file := r.FilePath
		if !isCSharpFile(file) && !isJSFamily(file) || isTestDoubleFile(file) || read == nil {
			continue
		}
		src, seen := sources[file]
		if !seen {
			if content, rerr := read(file); rerr == nil {
				src = fileImports{specs: moduleImports(file, content), ok: true}
			}
			sources[file] = src
		}
		if !src.ok {
			continue // the commit does not hold the file: nothing to judge it by
		}
		specs := src.specs
		p := provenance{r.BlobSHA, r.ValidFromRevisionID, r.LastVerifiedRevisionID, file}
		facts, loaded := readings[p]
		if !loaded {
			stored, err := g.store.ScanFactsForEvidence(domain, file, r)
			if err != nil {
				return 0, err
			}
			for _, raw := range stored {
				var reading []Fact
				if json.Unmarshal([]byte(raw), &reading) == nil {
					facts = append(facts, reading...)
				}
			}
			readings[p] = facts
		}
		origin, who := producerRowOrigin(r.ExtractorID)
		var rowFacts []Fact
		for _, f := range facts {
			if f.Kind == "produces" && f.To != "" && canonChannelName(f.To) == canonChannelName(r.ToNodeName) {
				rowFacts = append(rowFacts, f)
			}
		}
		if len(rowFacts) == 0 {
			rowFacts = []Fact{{Kind: "produces", To: r.ToNodeName, Origin: origin}}
		}
		// What the stored reading does not say, the row says: the edge's own metadata names the transport a
		// fresh scan proved, and the evidence text names a SendAsync call.
		var assertion verify.TextAssertion
		_ = json.Unmarshal([]byte(r.Assertion), &assertion)
		var meta struct {
			Transport string `json:"transport"`
		}
		_ = json.Unmarshal([]byte(r.EdgeMetadata), &meta)
		for i := range rowFacts {
			if rowFacts[i].Transport == "" {
				rowFacts[i].Transport = meta.Transport
			}
			if rowFacts[i].Method == "" && strings.Contains(assertion.Substring, "SendAsync") {
				rowFacts[i].Method = "SendAsync"
			}
		}
		detail := ""
		for _, f := range rowFacts {
			v := judgeFactChannel(f, file, specs, false)
			if v.LocalPush == "" {
				detail = ""
				break
			}
			detail = v.LocalPush
		}
		if detail == "" {
			continue
		}
		g.note(Disposition{File: file, Kind: "produces", Origin: origin, Stage: StageResolve,
			Outcome: OutcomeDropped, Code: CodeProducesLocalSkipped, Detail: detail + " (" + who + " producer row)", Result: r.EdgeKey})
		if _, ok := byFile[file]; !ok {
			files = append(files, file)
		}
		byFile[file] = append(byFile[file], r.EvidenceID)
	}
	sort.Strings(files)
	var total int64
	for _, file := range files {
		n, err := g.store.SupersedeEvidenceIDs(file, byFile[file], revisionID, "producer of a local push (websocket, SignalR)")
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}
