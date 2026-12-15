// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestExportedFuncsDocumented: every exported function and method of the
// package has a doc comment of its own, starting with its name. String and
// Error, documented by the interfaces they implement, may have none. A
// comment left above the wrong declaration fails here (PR #11: IsZero's
// comment ended up on WithResumePolicy, Request's on paramsFor).
func TestExportedFuncsDocumented(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() {
				continue
			}
			if fn.Doc == nil && fn.Recv != nil && (fn.Name.Name == "String" || fn.Name.Name == "Error") {
				continue
			}
			doc := ""
			if fn.Doc != nil {
				doc = fn.Doc.Text()
			}
			if first, _, _ := strings.Cut(doc, " "); first != fn.Name.Name {
				t.Errorf("%s: %s has no doc comment of its own (starts %q)", fset.Position(fn.Pos()), fn.Name.Name, first)
			}
		}
	}
}
