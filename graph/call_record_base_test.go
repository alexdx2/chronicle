package graph

import (
	"strings"
	"testing"
)

// A client that reads its base address from a record it is given (a tenant, a
// partner, a subscription row) and its path from an argument: every caller
// that spells the path is a call, whose base stays the name of the field.

const recordClient = `export interface Partner { hookUrl: string; secret: string }

async function postOnce(partner: Partner, event: string, body: object): Promise<unknown> {
  const res = await fetch(` + "`${partner.hookUrl}/${event}`" + `, {
    method: 'POST',
    headers: { Authorization: partner.secret },
    body: JSON.stringify(body),
  })
  return res.json()
}

export async function notifyPartner(partner: Partner, event: string, body: object): Promise<unknown> {
  try {
    return await postOnce(partner, event, body)
  } catch (err) {
    return postOnce(partner, event, body)
  }
}
`

func recordCalls(t *testing.T, files map[string]string) []string {
	t.Helper()
	files["src/partner/client.ts"] = recordClient
	cfg := w13Cfg(t, files)
	var fs []srcFacts
	for p := range files {
		fs = append(fs, srcFacts{p, []Fact{{Kind: "import", To: "./types"}}})
	}
	_, s, _ := resolveFiles(t, cfg, fs...)
	var out []string
	for _, r := range w13Rows(t, s) {
		via := ""
		if a := r.addr(); a != nil && a["via"] != nil {
			v := w13Via(t, a)[0]
			via, _ = v["name"].(string)
		}
		out = append(out, strings.TrimPrefix(r.to, "contract:endpoint:demo:")+" @"+r.file+":"+itoa(r.line)+" via "+via)
	}
	return out
}

func wantCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("calls:\n%s\nwant %d", strings.Join(got, "\n"), len(want))
	}
	for _, w := range want {
		hit := false
		for _, g := range got {
			p := strings.SplitN(w, " ", 2)
			hit = hit || strings.Contains(g, p[0]) && strings.HasSuffix(g, p[1]+" via partner.hookUrl")
		}
		if !hit {
			t.Errorf("no call %q in\n%s", w, strings.Join(got, "\n"))
		}
	}
}

func TestRecordBase_ImportedWrapperOfAWrapper(t *testing.T) {
	got := recordCalls(t, map[string]string{"src/orders.ts": `import { notifyPartner, type Partner } from './partner/client.js'

export async function placed(p: Partner, id: string) {
  await notifyPartner(p, 'order-placed', { id })
}
`})
	wantCalls(t, got, ":/order-placed @src/orders.ts:4")
}

func TestRecordBase_InjectedFunction(t *testing.T) {
	got := recordCalls(t, map[string]string{
		"src/orders.ts": `import { notifyPartner, type Partner } from './partner/client.js'

const realDeps = {
  now: Date.now,
  notifyPartner,
}

export async function placed(p: Partner, id: string, deps = realDeps) {
  await deps.notifyPartner(
    p,
    'order-placed',
    { id },
  )
}
`,
		"src/refunds.ts": `import { notifyPartner as realNotify, type Partner } from './partner/client.js'

const realDeps = { notifyPartner: realNotify }

async function change(deps: typeof realDeps, p: Partner, action: string, id: string) {
  return deps.notifyPartner(p, action, { id })
}

export async function refunded(p: Partner, id: string, deps = realDeps) {
  await change(deps, p, 'order-refunded', id)
}
`})
	wantCalls(t, got, ":/order-placed @src/orders.ts:9", ":/order-refunded @src/refunds.ts:10")
}

// A method of the same name on something else, an object that is given another
// function, and a path nobody spells are no calls of the client.
func TestRecordBase_SameNameElsewhereIsNoCall(t *testing.T) {
	got := recordCalls(t, map[string]string{
		"src/mail.ts": `export async function placed(mailer: any, id: string) {
  await mailer.notifyPartner(id, 'order-placed', { id })
}
`,
		"src/fake.ts": `import { notifyPartner } from './partner/client.js'
import { writeLog } from './log.js'

const fakeDeps = { notifyPartner: writeLog }

export async function placed(id: string, deps = fakeDeps) {
  await deps.notifyPartner(id, 'order-placed', { id })
}
export { notifyPartner }
`,
		"src/log.ts": "export async function writeLog(a: any, b: any, c: any) { return a }\n",
		"src/replay.ts": `import { notifyPartner, type Partner } from './partner/client.js'

export async function replay(p: Partner, item: any) {
  await notifyPartner(p, item.action, item.body)
}
`})
	wantCalls(t, got)
}
