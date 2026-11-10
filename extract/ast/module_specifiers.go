package ast

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// ModuleSpecifiers returns, in source order, the module specifiers a
// JavaScript or TypeScript file names, read from the tree-sitter parse:
//
//   - the source of every import statement (`import … from 'x'`, `import type`,
//     a side-effect `import 'x'`, `import k = require('x')`) and of every
//     export statement that has one (`export … from 'x'`, `export * from 'x'`);
//   - the string-literal argument of every call to `require(…)` and of every
//     dynamic `import(…)`, at any depth. A member call (`loader.require('x')`)
//     is not one.
//
// tsx selects the TSX grammar (.tsx, .jsx and plain JavaScript, where JSX is
// legal); otherwise the TypeScript grammar is used. Text in a comment, a
// string, a template literal or a JSX element is not a statement and yields
// nothing. A tree with errors still yields what parsed; no tree, no
// specifiers. A leading byte order mark is ignored. Specifiers are returned as
// written, relative ones included.
func ModuleSpecifiers(fileContent []byte, tsx bool) []string {
	src := bytes.TrimPrefix(fileContent, []byte("\xEF\xBB\xBF"))

	parser := sitter.NewParser()
	defer parser.Close()
	grammar := tree_sitter_typescript.LanguageTypescript()
	if tsx {
		grammar = tree_sitter_typescript.LanguageTSX()
	}
	if err := parser.SetLanguage(sitter.NewLanguage(grammar)); err != nil {
		return nil
	}
	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil
	}
	defer tree.Close()

	var out []string
	add := func(n *sitter.Node) {
		if s, ok := stringLiteralValue(n, src); ok {
			out = append(out, s)
		}
	}
	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		switch n.Kind() {
		case "import_statement", "export_statement", "import_require_clause":
			add(n.ChildByFieldName("source"))
		case "call_expression":
			if fn := n.ChildByFieldName("function"); fn != nil {
				k := fn.Kind()
				if k == "import" || (k == "identifier" && fn.Utf8Text(src) == "require") {
					if args := n.ChildByFieldName("arguments"); args != nil && args.NamedChildCount() > 0 {
						add(args.NamedChild(0))
					}
				}
			}
		}
		for i := uint(0); i < n.ChildCount(); i++ {
			if c := n.Child(i); c != nil {
				walk(c)
			}
		}
	}
	walk(tree.RootNode())
	return out
}

// stringLiteralValue returns the text between the quotes of a string node.
func stringLiteralValue(n *sitter.Node, src []byte) (string, bool) {
	if n == nil || n.Kind() != "string" {
		return "", false
	}
	text := n.Utf8Text(src)
	if len(text) < 2 {
		return "", false
	}
	return text[1 : len(text)-1], true
}
