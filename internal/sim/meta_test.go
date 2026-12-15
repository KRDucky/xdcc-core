// SPDX-License-Identifier: GPL-3.0-or-later

package sim

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestIndependence enforces the M4 rule: the simulator may not import the
// library it tests, or a shared bug would hide in both (DEVELOPMENT_PLAN §3.3).
// Only the standard library is allowed.
func TestIndependence(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	if len(files) == 0 {
		t.Fatal("no Go files found")
	}
	fset := token.NewFileSet()
	for _, f := range files {
		ast, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range ast.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") {
				t.Errorf("%s imports %q: the simulator uses the standard library only", f, path)
			}
		}
	}
}

// TestHeadersAndPurity: every file carries the licence header, and nothing
// uses unsafe, reflect or cgo (GO_PORT §3).
func TestHeadersAndPurity(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(b, []byte("// SPDX-License-Identifier: GPL-3.0-or-later\n")) {
			t.Errorf("%s: missing SPDX header", f)
		}
		for _, bad := range []string{`"unsafe"`, `"reflect"`, `import "C"`} {
			if bytes.Contains(b, []byte(bad)) && !strings.HasSuffix(f, "meta_test.go") {
				t.Errorf("%s uses %s", f, bad)
			}
		}
	}
}

// TestFaultCitations: every fault names itself and cites its source.
func TestFaultCitations(t *testing.T) {
	seen := map[string]bool{}
	for k := FaultKind(0); k < faultCount; k++ {
		if k.String() == "unknown fault" || k.Source() == "" {
			t.Errorf("fault %d has no name or source", k)
		}
		if seen[k.String()] {
			t.Errorf("fault name %q repeated", k)
		}
		seen[k.String()] = true
	}
	if faultCount.String() != "unknown fault" || faultCount.Source() != "" {
		t.Error("out-of-range fault has a name")
	}
	if Spec1994.String() != "spec-1994" || IrofferLike.String() != "iroffer-like" || Profile(9).String() != "unknown profile" {
		t.Error("profile names")
	}
}

// TestContentDeterminism: a seed gives the same bytes on any read pattern,
// and another seed gives different ones.
func TestContentDeterminism(t *testing.T) {
	const size = 3*seededBlock + 123
	a, b, c := Seeded(7, size), Seeded(7, size), Seeded(8, size)
	whole := make([]byte, size)
	if n := a.ReadAt(whole, 0); n != size {
		t.Fatalf("read %d", n)
	}
	var pieces []byte
	for off := uint64(0); off < size; {
		p := make([]byte, 1+off%9000)
		n := b.ReadAt(p, off)
		pieces = append(pieces, p[:n]...)
		off += uint64(n)
	}
	if !bytes.Equal(whole, pieces) {
		t.Fatal("piecewise read differs")
	}
	if a.SHA256() != Bytes(whole).SHA256() || a.SHA256() == c.SHA256() {
		t.Fatal("digest")
	}
	if a.ReadAt(make([]byte, 4), size) != 0 || Bytes(whole).ReadAt(make([]byte, 4), size+1) != 0 {
		t.Fatal("read past end")
	}
}

func TestParseLine(t *testing.T) {
	m := parseLine([]byte("@time=x :Nick!u@h PRIVMSG Bot :\x01DCC SEND a 1 2 3\x01\r\n"))
	if m.prefix != "Nick!u@h" || m.command != "PRIVMSG" || m.param(0) != "Bot" || nickOf(m.prefix) != "Nick" {
		t.Fatalf("%+v", m)
	}
	body, ok := ctcp(m.param(1))
	if !ok || body != "DCC SEND a 1 2 3" {
		t.Fatalf("ctcp %q %v", body, ok)
	}
	if body, ok := ctcp("\x01VERSION"); !ok || body != "VERSION" {
		t.Fatal("unterminated CTCP")
	}
	if fold("Nick[]\\~") != fold("nick{}|^") {
		t.Fatal("rfc1459 folding")
	}
	if parseLine([]byte("PING")).param(3) != "" {
		t.Fatal("missing param")
	}
}
