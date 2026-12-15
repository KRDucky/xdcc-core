// SPDX-License-Identifier: GPL-3.0-or-later

package golden

import "testing"

func TestShapeAbstractsData(t *testing.T) {
	same := []struct{ a, b string }{
		{`{"in":"0a0b","out":{"err":"TooLong"},"len":7}`, `{"in":"ffee00","out":{"err":"TooLong"},"len":512}`},
		{`{"ops":[["c","6e",0],["m","ascii"],["c","6e",5]],"out":"AALLAAAAAAL"}`, `{"ops":[["c","61",9],["m","ascii"]],"out":"LALALALALA"}`},
		{`{"k":"s","out":"LLLLLLLLLLAAAAAAAAAAA"}`, `{"k":"s","out":"AAALALALALALLLLLLL"}`},
	}
	for _, c := range same {
		if Shape([]byte(c.a)) != Shape([]byte(c.b)) {
			t.Errorf("shapes differ:\n%s\n%s", Shape([]byte(c.a)), Shape([]byte(c.b)))
		}
	}
	distinct := []struct{ a, b string }{
		{`{"out":{"err":"TooLong"}}`, `{"out":{"err":"Empty"}}`},
		{`{"ops":[["c","6e",0]],"ok":true}`, `{"ops":[["c","6e",0]],"ok":false}`},
		{`{"ops":[["c","6e",0],["m","ascii"]]}`, `{"ops":[["c","6e",0]]}`},
	}
	for _, c := range distinct {
		if Shape([]byte(c.a)) == Shape([]byte(c.b)) {
			t.Errorf("shapes equal: %s", Shape([]byte(c.a)))
		}
	}
}

func TestShapeKeepsStringBoundaries(t *testing.T) {
	got := Shape([]byte(`{"cfg":{"b":1,"w":60000000000,"k":16},"ops":[["c","615b315d",0],["m","rfc1459-strict"],["c","706c",30000]],"out":"AALLALAA","e":"a\"[b]"}`))
	want := `{"cfg":{"b":0,"w":0,"k":0},"ops":[["c","h",0],["m","-1459cfirst"]],"out":"AALLALAA","e":"a\"(b)"}`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestIsSample(t *testing.T) {
	if !IsSample([]byte(`{"k":"s","in":"00"}`)) || IsSample([]byte(`{"in":"00"}`)) || IsSample(nil) {
		t.Fatal("IsSample")
	}
}
