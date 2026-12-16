// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestExportedIdentifiersDocumented is the M10 acceptance check "100% of
// exported identifiers documented", for every public package of the module.
// It finds the packages itself, so a new one (such as link/ircclient) is
// covered without editing this test: every directory below the module root
// holding non-test Go files, except internal/, testdata/, tools/ (commands
// and their helpers), docs/ and package main.
//
// The rules, in the style of go doc:
//   - each package has a package comment starting "Package <name> ";
//   - each exported function, method and type has a doc comment of its own
//     whose first word is its name ("A" or "An" may come first). A comment
//     left above the wrong declaration fails here (PR #11: IsZero's comment
//     ended up on WithResumePolicy, Request's on paramsFor);
//   - each exported constant and variable has a doc or line comment of its
//     own, or sits in a parenthesised group whose doc comment covers it;
//   - each exported struct field and interface method has a doc comment or
//     a line comment.
//
// Methods on unexported types are skipped: go doc does not show them.
func TestExportedIdentifiersDocumented(t *testing.T) {
	dirs := publicPackageDirs(t)
	if !slices.Contains(dirs, ".") || !slices.Contains(dirs, "link") {
		t.Fatalf("package discovery found %v, which misses the root or link", dirs)
	}
	for _, dir := range dirs {
		checkPackageDocs(t, dir)
	}
}

// publicPackageDirs returns the module's public package directories,
// relative to the module root (this package's directory).
func publicPackageDirs(t *testing.T) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		base := d.Name()
		if path != "." {
			if base == "internal" || base == "testdata" || base == "tools" || base == "docs" ||
				strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir // a nested module is not part of this one
			}
		}
		if len(sourceFiles(t, path)) > 0 {
			dirs = append(dirs, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// sourceFiles lists the non-test Go files of one directory.
func sourceFiles(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range names {
		if !strings.HasSuffix(n, "_test.go") {
			out = append(out, n)
		}
	}
	return out
}

func checkPackageDocs(t *testing.T, dir string) {
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range sourceFiles(t, dir) {
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	pkg := files[0].Name.Name
	if pkg == "main" {
		return
	}
	hasPackageDoc := false
	for _, f := range files {
		if f.Doc != nil && strings.HasPrefix(f.Doc.Text(), "Package "+pkg+" ") {
			hasPackageDoc = true
		}
	}
	if !hasPackageDoc {
		t.Errorf("%s: package %s has no package comment starting \"Package %s \"", dir, pkg, pkg)
	}
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				checkFuncDoc(t, fset, d)
			case *ast.GenDecl:
				checkGenDeclDoc(t, fset, d)
			}
		}
	}
}

func checkFuncDoc(t *testing.T, fset *token.FileSet, fn *ast.FuncDecl) {
	if !fn.Name.IsExported() {
		return
	}
	if fn.Recv != nil && !ast.IsExported(receiverTypeName(fn.Recv)) {
		return
	}
	if !docNames(fn.Doc, fn.Name.Name) {
		t.Errorf("%s: %s has no doc comment of its own (starts %q)",
			fset.Position(fn.Pos()), fn.Name.Name, firstWords(fn.Doc))
	}
}

// receiverTypeName returns the name of a method's receiver type.
func receiverTypeName(recv *ast.FieldList) string {
	if len(recv.List) == 0 {
		return ""
	}
	expr := recv.List[0].Type
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

func checkGenDeclDoc(t *testing.T, fset *token.FileSet, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			if !s.Name.IsExported() {
				continue
			}
			doc := s.Doc
			if doc == nil && !d.Lparen.IsValid() {
				doc = d.Doc
			}
			if !docNames(doc, s.Name.Name) {
				t.Errorf("%s: type %s has no doc comment of its own (starts %q)",
					fset.Position(s.Pos()), s.Name.Name, firstWords(doc))
			}
			checkMembersDoc(t, fset, s)
		case *ast.ValueSpec:
			for _, name := range s.Names {
				if !name.IsExported() {
					continue
				}
				switch {
				case s.Doc != nil || s.Comment != nil:
				case d.Lparen.IsValid() && d.Doc != nil:
				case !d.Lparen.IsValid() && d.Doc != nil:
				default:
					t.Errorf("%s: %s has no doc or line comment, and no documented group",
						fset.Position(name.Pos()), name.Name)
				}
			}
		}
	}
}

// checkMembersDoc checks the exported fields of a struct type and the
// methods of an interface type.
func checkMembersDoc(t *testing.T, fset *token.FileSet, s *ast.TypeSpec) {
	var fields *ast.FieldList
	switch ty := s.Type.(type) {
	case *ast.StructType:
		fields = ty.Fields
	case *ast.InterfaceType:
		fields = ty.Methods
	default:
		return
	}
	for _, f := range fields.List {
		exported := false
		for _, n := range f.Names {
			exported = exported || n.IsExported()
		}
		if len(f.Names) == 0 { // embedded
			exported = ast.IsExported(embeddedName(f.Type))
		}
		if exported && f.Doc == nil && f.Comment == nil {
			t.Errorf("%s: %s.%s has no doc or line comment",
				fset.Position(f.Pos()), s.Name.Name, fieldLabel(f))
		}
	}
}

func embeddedName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return embeddedName(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.Ident:
		return e.Name
	}
	return ""
}

func fieldLabel(f *ast.Field) string {
	if len(f.Names) == 0 {
		return embeddedName(f.Type)
	}
	names := make([]string, len(f.Names))
	for i, n := range f.Names {
		names[i] = n.Name
	}
	return strings.Join(names, ", ")
}

// docNames reports whether doc's first word is name, optionally after "A"
// or "An", as go doc conventions allow.
func docNames(doc *ast.CommentGroup, name string) bool {
	if doc == nil {
		return false
	}
	words := strings.Fields(doc.Text())
	if len(words) > 1 && (words[0] == "A" || words[0] == "An") {
		words = words[1:]
	}
	return len(words) > 0 && strings.TrimRight(words[0], ",.:") == name
}

func firstWords(doc *ast.CommentGroup) string {
	if doc == nil {
		return ""
	}
	text := doc.Text()
	if len(text) > 30 {
		text = text[:30]
	}
	return text
}
