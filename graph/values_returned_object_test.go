package graph

import (
	"strings"
	"testing"
)

// An address one function builds and hands back in an object, next to the
// credential that goes with it: `door.url` is what the function wrote there.

const doorSource = `const DEFAULT_URL = 'https://ledger.acme.io'

export function ledgerDoor(): { url: string; secret: string } | null {
  const secret = process.env.LEDGER_SECRET
  if (!secret) return null
  const base = (process.env.LEDGER_URL || DEFAULT_URL).replace(/\/$/, '')
  return { url: ` + "`${base}/entries`" + `, secret }
}
`

func TestCallSites_AddressReturnedInAnObject(t *testing.T) {
	const want = "GET LEDGER_URL/entries"
	send := `
export function send(x: Entry): void {
  const door = ledgerDoor()
  if (!door) return
  void fetch(door.url, { headers: { 'x-secret': door.secret } })
}
`
	t.Run("in the same file", func(t *testing.T) {
		_, sites := sitesOf(t, map[string]string{"src/ledger.ts": doorSource + send}, "src/ledger.ts")
		if got := siteLines(sites); got != "13 "+want {
			t.Errorf("got %q", got)
		}
	})
	t.Run("imported", func(t *testing.T) {
		_, sites := sitesOf(t, map[string]string{
			"src/ledger.ts": doorSource,
			"src/send.ts":   "import { ledgerDoor } from './ledger'\n" + send,
		}, "src/send.ts")
		if got := siteLines(sites); got != "6 "+want {
			t.Errorf("got %q", got)
		}
	})
	t.Run("through an injected fetch", func(t *testing.T) {
		_, sites := sitesOf(t, map[string]string{
			"src/ledger.ts": doorSource,
			"src/send.ts": `import { ledgerDoor } from './ledger'
const defaults = { fetchFn: fetch }
export async function push(ids: string[], deps = defaults): Promise<void> {
  const door = ledgerDoor()
  if (!door) return
  await Promise.all(ids.map(async (id) => {
    const res = await deps.fetchFn(door.url, { method: 'POST', body: id })
  }))
}
`,
		}, "src/send.ts")
		if got := siteLines(sites); got != "7 POST LEDGER_URL/entries" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("a member bound to something else is no request", func(t *testing.T) {
		_, sites := sitesOf(t, map[string]string{
			"src/ledger.ts": doorSource,
			"src/send.ts": `import { ledgerDoor } from './ledger'
const defaults = { sendFn: writeRow }
export async function push(id: string, deps = defaults): Promise<void> {
  const door = ledgerDoor()
  if (!door) return
  await deps.sendFn(door.url, id)
}
`,
		}, "src/send.ts")
		if got := siteLines(sites); strings.Contains(got, "LEDGER_URL") {
			t.Errorf("got %q", got)
		}
	})
	t.Run("two returns that disagree stay unknown", func(t *testing.T) {
		_, sites := sitesOf(t, map[string]string{"src/a.ts": `function door(x: boolean) {
  if (x) return { url: 'https://one.acme.io/a' }
  return { url: 'https://two.acme.io/b' }
}
export function send() {
  const d = door(true)
  return fetch(d.url)
}
`}, "src/a.ts")
		if got := siteLines(sites); got == "7 GET https://one.acme.io/a" || got == "7 GET https://two.acme.io/b" {
			t.Errorf("must not guess: %q", got)
		}
	})
}
