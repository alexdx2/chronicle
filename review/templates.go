package review

import "strings"

// endpointName reads "GET /orders/:id" out of an endpoint's key
// (contract:endpoint:<domain>:<method>:<path>); "" for any other key.
func endpointName(key string) string {
	parts := strings.SplitN(key, ":", 5)
	if len(parts) != 5 || parts[0] != "contract" || parts[1] != "endpoint" || parts[3] == "" || parts[4] == "" {
		return ""
	}
	return strings.ToUpper(parts[3]) + " " + parts[4]
}
