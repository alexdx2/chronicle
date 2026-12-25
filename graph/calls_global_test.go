package graph

import "testing"

// A worker's handler is a method called fetch. The platform's fetch stays a
// request in every file that binds no name of its own.
func TestCalls_PlatformFetchBesideAWorker(t *testing.T) {
	worker := "export default {\n  async fetch(request: Request, env: Env): Promise<Response> {\n    const up = new Request(request)\n    await fetch('https://log.acme.io/seen')\n    return await fetch(up)\n  },\n}\n"
	own := "export async function fetch(base: string, path: string) {\n  return http.get(`${base}${path}`)\n}\n"
	call := "export async function pay(id: string) {\n  return fetch(`https://pay.acme.io/v1/pay/${id}`, { method: 'POST' })\n}\n"
	files := map[string]string{
		"edge/src/index.ts":    worker,
		"edge/src/deliver.ts":  call,
		"app/src/pay.ts":       call,
		"app/src/own/http.ts":  own,
		"app/src/imported.ts":  "import { fetch } from './own/http'\nexport const orders = () => fetch('https://api.acme.io', '/orders')\n",
		"app/src/declared.ts":  "function fetch(u: string) {\n  return queue.push(u)\n}\nexport const x = () => fetch('https://none.acme.io/x')\n",
		"app/src/own/other.ts": call,
		"app/src/renamed.ts":   "import { fetch as send } from './own/http'\n" + call,
		"app/src/field.ts":     "class Client {\n  private fetch = this.http.get\n  ping() {\n    return fetch('https://pay.acme.io/v1/ping')\n  }\n}\n",
	}
	for file, want := range map[string][]string{
		"edge/src/index.ts":    {"3 GET {request}", "4 GET https://log.acme.io/seen"},
		"edge/src/deliver.ts":  {"2 POST https://pay.acme.io/v1/pay/{id}"},
		"app/src/pay.ts":       {"2 POST https://pay.acme.io/v1/pay/{id}"},
		"app/src/own/other.ts": {"2 POST https://pay.acme.io/v1/pay/{id}"},
		"app/src/imported.ts":  {"2 GET https://api.acme.io/orders"},
		"app/src/declared.ts":  nil,
		"app/src/renamed.ts":   {"3 POST https://pay.acme.io/v1/pay/{id}"},
		"app/src/field.ts":     {"4 GET https://pay.acme.io/v1/ping"},
	} {
		t.Run(file, func(t *testing.T) {
			_, sites := sitesOf(t, files, file)
			wantSites(t, sites, want...)
		})
	}
}
