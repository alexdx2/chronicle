package graph

import (
	"encoding/json"
	"strings"

	"github.com/alexdx2/chronicle-core/extract/ast"
	"github.com/alexdx2/chronicle-core/extract/deterministic"
	"github.com/alexdx2/chronicle-core/extract/prisma"
	"github.com/alexdx2/chronicle-core/extract/rules"
)

// MergeASTFacts computes server-side AST semantic facts for filePath and unions
// them with the LLM-supplied facts from the artifact. It returns the merged
// facts JSON string and the detected from_type (may be "" if AST finds none).
//
// The merge strategy:
//   - Run tree-sitter AST + rules for TypeScript files, prisma extractor for .prisma.
//   - Deduplicate: a fact is a duplicate when kind + lowercased "to"/"target" + method all match.
//   - On duplicate, keep the LLM fact (richer fields like to_type/symbols).
//   - If llmFromType is empty and AST detected one, use the AST from_type.
//
// tech is the manifest tech list; nil/empty falls back to DefaultRulesets (NestJS+GraphQL+WebSocket).
func MergeASTFacts(filePath string, llmFacts []map[string]any, llmFromType string, tech []string) (mergedFacts []map[string]any, fromType string) {
	return MergeASTFactsNoted(filePath, llmFacts, llmFromType, tech, nil)
}

// MergeASTFactsNoted is MergeASTFacts that records, in led, every parser fact
// the merge added to the answer and every one the model's fact absorbed.
func MergeASTFactsNoted(filePath string, llmFacts []map[string]any, llmFromType string, tech []string, led *Ledger) (mergedFacts []map[string]any, fromType string) {
	fromType = llmFromType
	union := func(parser, model []map[string]any) []map[string]any {
		return unionFactsNoted(parser, model, func(f map[string]any, outcome, code, detail string) {
			raw, _ := json.Marshal(f)
			kind, _ := f["kind"].(string)
			line, _ := f["line"].(float64)
			led.Add(Disposition{File: filePath, Line: int(line), Kind: kind, Origin: OriginAST, Stage: StageMerge,
				Raw: raw, Outcome: outcome, Code: code, Detail: detail})
		})
	}
	// --- TypeScript ---
	if isTypeScriptFile(filePath) {
		content := readFileContent(filePath)
		if content != nil {
			ruleRegistry := rules.NewRegistry(rules.RulesetsForTech(tech)...)
			rawResult := ast.ExtractTypeScript(content)
			semantic := ruleRegistry.Apply(rawResult)

			astFacts := parseFacts(semantic.FactsJSON())

			// AST classification from decorators is ground truth — it wins over the LLM's
			// from_type when there is a conflict.  LLMs mislabel gateways (@WebSocketGateway
			// → "provider", not "controller") and modules.  Only keep the LLM's value when
			// the AST has no opinion (semantic.FromType == "").
			if semantic.FromType != "" {
				fromType = semantic.FromType
			}

			mergedFacts = union(astFacts, llmFacts)
			return mergedFacts, fromType
		}
	}

	// --- Prisma ---
	if strings.HasSuffix(filePath, ".prisma") {
		content := readFileContent(filePath)
		if content != nil {
			prismaResult := prisma.Extract(content)
			var astFacts []map[string]any
			for _, m := range prismaResult.Models {
				astFacts = append(astFacts, map[string]any{
					"kind": "model", "name": m.Name,
					"file_path": filePath, "line": m.Line,
				})
				// Field-level facts: every field (scalars included) becomes a
				// data:field node so impact can answer field-precision queries.
				for _, f := range m.Fields {
					astFacts = append(astFacts, map[string]any{
						"kind": "model_field", "from": m.Name, "to": f.Name,
						"to_type": f.Type, "file_path": filePath,
					})
				}
			}
			for _, e := range prismaResult.Enums {
				astFacts = append(astFacts, map[string]any{
					"kind": "enum", "name": e.Name,
					"file_path": filePath, "line": e.Line,
				})
			}
			for _, r := range prismaResult.Relations {
				astFacts = append(astFacts, map[string]any{
					"kind": "model_relation", "from": r.From,
					"to": r.To, "field_name": r.FieldName,
				})
			}
			if len(astFacts) > 0 && fromType == "" {
				fromType = "schema"
			}
			mergedFacts = union(astFacts, llmFacts)
			return mergedFacts, fromType
		}
	}

	// --- C# / .NET — deterministic regex extraction (no tree-sitter grammar yet) ---
	lower := strings.ToLower(filePath)
	if strings.HasSuffix(lower, ".cs") || strings.HasSuffix(lower, ".csproj") {
		content := readFileContent(filePath)
		if content != nil {
			cands := deterministic.ExtractCandidates(filePath, content)
			var detFacts []map[string]any
			detTopics := map[string]bool{}
			detFromType := ""
			for _, c := range cands {
				if c.Kind == "injects" {
					// AddScoped<I,Impl> registrations are DI wiring hints for the
					// agent, not constructor injection — never merge as facts.
					continue
				}
				f := map[string]any{"kind": c.Kind}
				if c.To != "" {
					f["to"] = c.To
				}
				if c.Method != "" {
					f["method"] = c.Method
				}
				if c.Target != "" {
					f["target"] = c.Target
				}
				if c.Transport != "" {
					f["transport"] = c.Transport
				}
				if c.Kind == "consumes" {
					detTopics[strings.ToLower(c.To)] = true
				}
				if detFromType == "" && c.FromType != "" {
					detFromType = c.FromType
				}
				detFacts = append(detFacts, f)
			}
			// Subscribe("topic") strings are the broker truth. LLMs often emit the
			// deserialized payload class ("BattleResultEvent") as the consumes
			// target — drop LLM consumes facts that don't match a deterministic
			// topic when hard Subscribe evidence exists.
			if len(detTopics) > 0 {
				filtered := llmFacts[:0]
				for _, f := range llmFacts {
					if kind, _ := f["kind"].(string); kind == "consumes" {
						to, _ := f["to"].(string)
						if !detTopics[strings.ToLower(to)] {
							continue
						}
					}
					filtered = append(filtered, f)
				}
				llmFacts = filtered
			}
			if fromType == "" && detFromType != "" {
				fromType = detFromType
			}
			// DbContext subclasses are injectable providers, not entity files —
			// deterministic override regardless of the LLM's from_type guess.
			if strings.Contains(string(content), ": DbContext") {
				fromType = "provider"
			}
			// Entity files: when every substantive fact is a data definition the
			// file IS a model file, whatever the LLM guessed. DbContext classes
			// stay providers (they are injectable), detected by base class.
			if len(llmFacts) > 0 && !strings.Contains(string(content), "DbContext") {
				allData := true
				for _, f := range llmFacts {
					k, _ := f["kind"].(string)
					if k != "model" && k != "enum" && k != "model_relation" && k != "parent" {
						allData = false
						break
					}
				}
				if allData {
					fromType = "model"
				}
			}
			mergedFacts = union(detFacts, llmFacts)
			return mergedFacts, fromType
		}
	}

	// Not a file we compute AST for — return LLM facts unchanged.
	return llmFacts, fromType
}

// MergeASTFactsJSON is the string-in/string-out variant used by commit handlers.
// llmFactsJSON is the raw JSON string from the artifact ("[]" or valid JSON array).
// Returns merged facts as a JSON string and the resolved from_type.
func MergeASTFactsJSON(filePath, llmFactsJSON, llmFromType string, tech []string) (string, string) {
	return MergeASTFactsJSONNoted(filePath, llmFactsJSON, llmFromType, tech, nil)
}

// MergeASTFactsJSONNoted is MergeASTFactsJSON recording the merge in led.
func MergeASTFactsJSONNoted(filePath, llmFactsJSON, llmFromType string, tech []string, led *Ledger) (string, string) {
	llmFacts := parseFacts(llmFactsJSON)
	merged, fromType := MergeASTFactsNoted(filePath, llmFacts, llmFromType, tech, led)
	if len(merged) == 0 {
		return llmFactsJSON, fromType
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return llmFactsJSON, fromType
	}
	return string(b), fromType
}

// parseFacts decodes a JSON array of fact objects. Returns nil on failure/empty.
func parseFacts(factsJSON string) []map[string]any {
	if factsJSON == "" || factsJSON == "[]" || factsJSON == "null" {
		return nil
	}
	var facts []map[string]any
	if err := json.Unmarshal([]byte(factsJSON), &facts); err != nil {
		return nil
	}
	return facts
}

// factKey returns a dedup key for a fact: "kind|target|method" (all lowercased).
// The target is the one field the resolver reads for the kind, after the
// resolver's own alias resolution — a value in any other field is not what
// the fact is about, so it never makes two facts the same.
func factKey(f map[string]any) string {
	n := make(map[string]any, len(f))
	for k, v := range f {
		n[k] = v
	}
	normalizeFactAliases(n)
	f = n
	kind, _ := f["kind"].(string)
	field, _ := factTargetField(kind)
	val, _ := f[field].(string)
	method, _ := f["method"].(string)
	k := strings.ToLower(kind)
	v := strings.ToLower(val)
	// Field identity is model-scoped: Battle.id and Cat.id are different facts.
	if k == "model_field" || k == "field_usage" {
		owner, _ := f["from"].(string)
		if owner == "" {
			owner, _ = f["target"].(string)
		}
		v = strings.ToLower(owner) + "." + v
	}
	// method is identity only where it disambiguates (GET vs POST /x, call sites);
	// for topic/eventing kinds the topic name IS the identity — AST and LLM
	// record different method names for the same emit/handler.
	if k != "endpoint" && k != "call" && k != "http_call" && k != "calls_endpoint" {
		method = ""
	}
	if k == "endpoint" {
		// AST emits route fragments ("status"), LLMs emit full paths
		// ("/jerry/status") — dedupe on the trailing segment within a file.
		v = strings.Trim(v, "/")
		if i := strings.LastIndex(v, "/"); i >= 0 {
			v = v[i+1:]
		}
	}
	return k + "|" + v + "|" + strings.ToLower(method)
}

// unionFacts merges AST facts with LLM facts, keeping LLM facts on duplicate.
// Result order: non-duplicate AST facts first, then all LLM facts.
//
// Origin tagging (confidence redesign §2): every fact in the merged stream
// records where it came from so downstream evidence can carry the right
// extractor identity ("chronicle-ast" vs "chronicle-scan"):
//   - AST-only fact            → "origin":"ast"
//   - LLM fact matching an AST fact (factKey dedup) → "origin":"ast+llm"
//   - pure LLM fact            → untagged (llm is the default)
//
// R7d: when an LLM fact wins over a duplicate AST fact, fields that the LLM fact
// lacks but the AST fact has are copied over. This preserves deterministic fields
// like "transport" (tagged by AST rules) that LLMs often omit. Without this, an
// LLM "consumes battle.result" (no transport) would beat an AST "consumes
// battle.result [transport=local]", and the local-skip guard would never fire.
func unionFacts(astFacts, llmFacts []map[string]any) []map[string]any {
	return unionFactsNoted(astFacts, llmFacts, nil)
}

// unionFactsNoted is unionFacts that says, for every parser fact, whether it
// was added to the answer or absorbed by the model's fact of the same key.
func unionFactsNoted(astFacts, llmFacts []map[string]any, note func(f map[string]any, outcome, code, detail string)) []map[string]any {
	// Index LLM facts by dedup key for fast lookup.
	llmByKey := make(map[string]int, len(llmFacts)) // key → index in llmFacts
	for i, f := range llmFacts {
		llmByKey[factKey(f)] = i
	}

	// For each AST fact that matches an LLM fact, copy AST-only fields to the LLM fact.
	corroborated := make([]bool, len(astFacts))
	for ai, astF := range astFacts {
		idx, dup := llmByKey[factKey(astF)]
		if !dup {
			continue
		}
		llmF := llmFacts[idx]
		// Same target is not enough: a model fact about another source is
		// another claim and must not inherit the structural tier.
		if lf, _ := llmF["from"].(string); lf != "" {
			if af, _ := astF["from"].(string); af != lf {
				continue
			}
		}
		corroborated[ai] = true
		// The surviving LLM fact is corroborated by AST — mark it.
		llmF["origin"] = "ast+llm"
		// Copy fields present in AST but absent in LLM. "from" too: a model
		// fact that names no source is about the parser's source, and without
		// it the resolver would drop the relation the parser found.
		fields := []string{"transport", "to_type", "from"}
		if kind, _ := astF["kind"].(string); kind == "produces" || kind == "consumes" {
			// The call the parser read classifies the channel when it is positive broker evidence
			// (Confluent.Kafka ProduceAsync, Subscribe): the model's answer names the topic and mostly no
			// method (the dotnet prompt teaches {"kind":"produces","to":"x"}), and factKey blanks the method
			// for these kinds, so the two facts met without it. SendAsync is NOT copied: it is the call of a
			// SignalR push and of broker clients alike (EasyNetQ, Azure Event Hubs), and a model fact that
			// names no method must not become a "websocket push" because the parser guessed one.
			if m, _ := astF["method"].(string); brokerEvidenceMethod(m) {
				fields = append(fields, "method")
			}
		}
		for _, field := range fields {
			if astVal, ok := astF[field]; ok {
				if astVal != nil && astVal != "" {
					if _, hasInLLM := llmF[field]; !hasInLLM {
						llmF[field] = astVal
					} else if s, ok := llmF[field].(string); ok && s == "" {
						llmF[field] = astVal
					}
				}
			}
		}
		llmFacts[idx] = llmF
	}

	var result []map[string]any
	// Add AST facts that don't have a matching LLM fact.
	for i, f := range astFacts {
		if !corroborated[i] {
			f["origin"] = "ast"
			result = append(result, f)
			if note != nil {
				note(f, OutcomeAdded, CodeMergeASTAdded, "")
			}
		} else if note != nil {
			note(f, OutcomeMerged, CodeMergeASTDup, "the model stated the same fact")
		}
	}
	// Append all LLM facts (they always win on overlap, now enriched with AST-only fields).
	result = append(result, llmFacts...)
	return result
}

// brokerEvidenceMethod: a call name that proves a broker by itself, so the parser's reading of it may be copied
// onto a corroborating model fact. A name that several kinds of client share (SendAsync) is not.
func brokerEvidenceMethod(m string) bool {
	return strings.EqualFold(m, "ProduceAsync") || strings.EqualFold(m, "Subscribe")
}

// factExtractorID maps a fact's origin tag (set by unionFacts) to the evidence
// extractor identity. Facts the AST merge produced or corroborated ("ast",
// "ast+llm") are deterministic — their evidence carries "chronicle-ast".
// Pure-LLM facts (untagged or "llm") keep "chronicle-scan".
func factExtractorID(fact Fact) string {
	if fact.Origin == depsOrigin {
		return DepsExtractorID
	}
	if strings.Contains(fact.Origin, "ast") {
		return "chronicle-ast"
	}
	return "chronicle-scan"
}
