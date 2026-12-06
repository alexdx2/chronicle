package graph

import (
	"encoding/json"
	"strings"

	"github.com/alexdx2/chronicle-core/verify"
)

// endpointAssertion supplies the path check for model evidence. Structural
// facts keep their existing assertion. The boolean counts readable model
// claims that the strict check could assess but did not support.
func (g *Graph) endpointAssertion(filePath, path, method string, line int, modelOnly bool) (json.RawMessage, bool) {
	assertion := verify.TextAssertion{Substring: path}
	unsupported := false
	if modelOnly {
		assertion.Context, assertion.File, assertion.Line = verify.EndpointPathContext, filePath, line
		assertion.Method = strings.ToUpper(method)
		if assertion.Method == "" {
			assertion.Method = "GET"
		}
		if source, ok := g.readSourceForConfig(filePath); ok {
			unsupported = verify.CheckEndpointPathForMethod([]byte(source), filePath, path, assertion.Method, line).Status == "unverified"
		}
	}
	raw, _ := json.Marshal(assertion)
	return raw, unsupported
}
