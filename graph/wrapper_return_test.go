package graph

import "testing"

// returnsFirstParam reads the function's own returns from balanced body and expression spans.
func TestReturnsFirstParam_SpansAreBalanced(t *testing.T) {
	cases := []struct {
		name, src string
		want      bool
	}{
		{"plain", "export function w(builder) { return builder; }", true},
		{"object method return", "export function w(builder) { const o = { init() { prepare(); return builder; } }; return o; }", false},
		{"object method in returned object", "export function w(builder) { return { init() { prepare(); return builder; } }; }", false},
		{"arrow property", "export function w(builder) { const o = { init: () => { prepare(); return builder; } }; return o; }", false},
		{"for await", "export async function w(builder) { for await (const x of src) { return builder; } return other; }", true},
		{"for of", "export function w(builder) { for (const x of xs) { return builder; } return other; }", true},
		{"else if", "export function w(builder) { if (a) { x(); } else if (b) { return builder; } return other; }", true},
		{"paren arrow", "export const w = (builder) => (builder);", true},
		{"bare paren arrow", "export const w = builder => (builder);", true},
		{"paren await arrow", "export const w = async (builder) => (await builder);", true},
		{"paren call arrow", "export const w = (builder) => (make(builder));", false},
		{"arrow other", "export const w = (builder) => other;", false},
		{"return paren", "export function w(builder) { return (builder); }", true},
		{"return proxy", "export function w(builder) { return new Proxy(builder, {}); }", true},
		{"return call", "export function w(builder) { return make(builder); }", false},
		{"nested function return", "export function w(builder) { function h() { return builder; } return { n: h() }; }", false},
		{"nested arrow return", "export function w(builder) { const e = (x) => { return builder; }; return {}; }", false},
		{"switch return", "export function w(builder) { switch (k) { case 1: return builder; } return other; }", true},
		{"catch return", "export function w(builder) { try { x(); } catch (e) { return builder; } return other; }", true},
		{"method named return", "export function w(builder) { iterator.return(builder); return mock; }", false},
		{"optional method named return", "export function w(builder) { iterator?.return(builder); return mock; }", false},
		{"own return after a method named return", "export function w(builder) { it.return(other); return builder; }", true},
		{"object method await", "export function w(builder) { const o = { await() { return builder; } }; return o; }", false},
		{"object method default call", "export function w(builder) { const o = { init(x = fn()) { return builder; } }; return o; }", false},
		{"function default call", "export function w(builder) { function h(x = fn()) { return builder; } return h; }", false},
		{"arrow default call", "export function w(builder) { const h = (x = fn()) => { return builder; }; return h; }", false},
		{"for await still control", "export async function w(builder) { for await (const x of src) { return builder; } return other; }", true},
		{"typed", "export function w<B>(builder: B): B { return builder; }", true},
	}
	for _, c := range cases {
		if got := returnsFirstParam(c.src, "w"); got != c.want {
			t.Errorf("%s: returnsFirstParam = %v, want %v", c.name, got, c.want)
		}
	}
}
