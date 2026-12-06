package graph

import (
	"encoding/json"

	"github.com/alexdx2/chronicle-core/validate"
	"github.com/alexdx2/chronicle-core/verify"
)

func (g *Graph) channelEvidenceInput(filePath string, fact Fact, rawTo, extractorID string, revisionID int64) validate.EvidenceInput {
	assertion := verify.TextAssertion{Substring: channelEvidence(fact, rawTo)}
	input := validate.EvidenceInput{
		SourceKind: "file", FilePath: filePath,
		ExtractorID: extractorID, ExtractorVersion: "1.0",
		Confidence: 0.95, RevisionID: revisionID, AssertionKind: "text_contains",
	}
	if !g.detOn() && extractorID == "chronicle-scan" && fact.Origin != configUseOrigin && !verify.IsChannelConfigFile(filePath) {
		assertion.Context, assertion.File, assertion.Line = verify.ChannelNameContext, filePath, fact.Line
		input.LineStart, input.LineEnd = fact.Line, fact.Line
	}
	raw, _ := json.Marshal(assertion)
	input.Assertion = string(raw)
	return input
}
