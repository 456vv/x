// Copyright 2011 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package template

// Tests for the extensions to text/template implemented by this package:
//
//   - functions and methods may return several values, which are assigned to
//     several variables at once: {{$a, $b := f}}
//   - {{loose}} stops a returned error from aborting the execution
//   - {{return}} ends the execution of the template it appears in

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// multiReturnData is the dot of the tests below. Methods are used to check that
// methods, not just functions, may return several values.
type multiReturnData struct {
	List []string
	Fn   func() (string, int)
}

func (multiReturnData) Pair() (string, int)         { return "x", 42 }
func (multiReturnData) Triple() (string, int, bool) { return "x", 42, true }
func (multiReturnData) Fail() (string, error)       { return "partial", errors.New("boom") }
func (multiReturnData) OK() (string, error)         { return "fine", nil }
func (multiReturnData) TwoNonError() (string, bool) { return "val", true }
func (multiReturnData) Nothing()                    {}
func (multiReturnData) One() string                 { return "one" }
func (multiReturnData) Lookup(key string) (string, error) {
	if key == "bad" {
		return "", errors.New("nokey")
	}
	return "v:" + key, nil
}

// multiReturnFuncs holds the same shapes as plain functions.
func multiReturnFuncs() FuncMap {
	return FuncMap{
		"pair":        func() (string, int) { return "x", 42 },
		"triple":      func() (string, int, bool) { return "x", 42, true },
		"fail":        func() (string, error) { return "partial", errors.New("boom") },
		"ok":          func() (string, error) { return "fine", nil },
		"twoNonError": func() (string, bool) { return "val", true },
		"nothing":     func() {},
		"one":         func() string { return "one" },
		"listErr":     func() ([]string, error) { return []string{"a", "b"}, nil },
	}
}

// execMultiReturn parses and executes text with multiReturnFuncs installed.
func execMultiReturn(t *testing.T, text string, data any) (string, error) {
	t.Helper()
	tmpl, err := New("t").Funcs(multiReturnFuncs()).Parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = tmpl.Execute(&b, multiReturnData{
		List: []string{"a", "b"},
		Fn:   func() (string, int) { return "fn", 7 },
	})
	return b.String(), err
}

func TestMultiReturn(t *testing.T) {
	data := multiReturnData{
		List: []string{"a", "b"},
		Fn:   func() (string, int) { return "fn", 7 },
	}
	tests := []struct {
		name string
		text string
		want string
	}{
		// One result keeps working as before.
		{"one func", `{{one}}`, "one"},
		{"one method", `{{.One}}`, "one"},
		{"one declared", `{{$a := one}}{{$a}}`, "one"},
		// Several results, functions and methods.
		{"two funcs", `{{$a, $b := pair}}{{$a}}|{{$b}}`, "x|42"},
		{"three funcs", `{{$a, $b, $c := triple}}{{$a}}|{{$b}}|{{$c}}`, "x|42|true"},
		{"two methods", `{{$a, $b := .Pair}}{{$a}}|{{$b}}`, "x|42"},
		{"three methods", `{{$a, $b, $c := .Triple}}{{$a}}|{{$b}}|{{$c}}`, "x|42|true"},
		{"second is not an error", `{{$a, $b := twoNonError}}{{$a}}|{{$b}}`, "val|true"},
		{"nil error is dropped", `{{$a := ok}}{{$a}}`, "fine"},
		{"nil error in method", `{{$a := .OK}}{{$a}}`, "fine"},
		{"method with args", `{{$a := .Lookup "k"}}{{$a}}`, "v:k"},
		{"method with args loose", `{{loose}}{{$a, $b := .Lookup "k"}}{{$a}}|{{$b}}`, "v:k|<nil>"},
		// Assignment form, to variables that already exist.
		{"assign", `{{$a := ""}}{{$b := 0}}{{$a, $b = pair}}{{$a}}|{{$b}}`, "x|42"},
		// No results at all is printed as nothing.
		{"no result func", `[{{nothing}}]`, "[]"},
		{"no result method", `[{{.Nothing}}]`, "[]"},
		// The call builtin passes all results through.
		{"call", `{{$a, $b := call .Fn}}{{$a}}|{{$b}}`, "fn|7"},
		// Multi-value results work inside control actions too.
		{"in if", `{{if $a, $b := pair}}{{$a}}|{{$b}}{{end}}`, "x|42"},
		{"in with", `{{with $a, $b := pair}}{{$a}}|{{$b}}{{end}}`, "x|42"},
		// Range keeps its own meaning for two variables.
		{"range", `{{range $i, $v := .List}}{{$i}}:{{$v}} {{end}}`, "0:a 1:b "},
		// {{loose}} lets a returned error through as a value.
		{"loose two vars", `{{loose}}{{$a, $b := fail}}{{$a}}|{{$b}}`, "partial|boom"},
		{"loose one var", `{{loose}}{{$a := fail}}{{$a}}`, "partial"},
		{"loose method", `{{loose}}{{$a, $b := .Fail}}{{$a}}|{{$b}}`, "partial|boom"},
		{"loose nil error", `{{loose}}{{$a := ok}}{{$a}}`, "fine"},
		{"loose keeps nil error", `{{loose}}{{$a, $b := ok}}{{$a}}|{{$b}}`, "fine|<nil>"},
		// In loose mode a single-value context takes the first value.
		{"loose print", `{{loose}}{{pair}}`, "x"},
		{"loose print method", `{{loose}}{{.Pair}}`, "x"},
		{"loose range", `{{loose}}{{range listErr}}{{.}}{{end}}`, "ab"},
		// {{loose}} reaches invoked templates.
		{"loose in template",
			`{{define "sub"}}{{$a, $b := fail}}{{$a}}|{{$b}}{{end}}{{loose}}{{template "sub"}}`,
			"partial|boom"},
		// {{return}} ends the template it appears in.
		{"return top", `x{{return}}y`, "x"},
		{"return in template",
			`{{define "sub"}}a{{return}}b{{end}}{{template "sub"}}c`, "ac"},
		{"return in if",
			`{{define "sub"}}{{if true}}a{{return}}{{end}}b{{end}}{{template "sub"}}c`, "ac"},
		{"return in range",
			`{{define "sub"}}{{range .List}}{{.}}{{return}}{{end}}b{{end}}{{template "sub" .}}c`, "ac"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := execMultiReturn(t, test.text, data)
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", test.text, err)
			}
			if got != test.want {
				t.Errorf("%s: got %q, want %q", test.text, got, test.want)
			}
		})
	}
}

func TestMultiReturnErrors(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string // substring of the expected error
	}{
		{"print two values", `{{pair}}`, "multiple-value"},
		{"print two values method", `{{.Pair}}`, "multiple-value"},
		{"one variable two values", `{{$a := pair}}{{$a}}`, "assignment mismatch: 1 variables but pair returns 2 values"},
		{"two variables one value", `{{$a, $b := one}}{{$a}}`, "assignment mismatch: 2 variables but one returns 1 values"},
		{"two variables no value", `{{$a, $b := nothing}}{{$a}}`, "assignment mismatch: 2 variables"},
		{"three variables two values", `{{$a, $b, $c := pair}}`, "assignment mismatch: 3 variables but pair returns 2 values"},
		// A pipeline may only end with a multi-value call.
		{"piped", `{{pair | printf "%v"}}`, "multiple-value"},
		// An error result stops execution unless {{loose}} is used.
		{"error result", `{{$a, $b := fail}}`, "boom"},
		{"error result method", `{{$a, $b := .Fail}}`, "boom"},
		{"error result method with args", `{{$a, $b := .Lookup "bad"}}`, "nokey"},
		{"error result one var", `{{$a := fail}}{{$a}}`, "boom"},
		// A range pipeline is a single value.
		{"range multi", `{{range $a, $b := pair}}{{$a}}{{end}}`, "multiple-value"},
		// A field cannot be taken from a multi-value call.
		{"chain", `{{.Pair.Len}}`, "multiple-value"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := execMultiReturn(t, test.text, nil)
			if err == nil {
				t.Fatalf("%s: expected error containing %q, got none", test.text, test.want)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("%s: expected error containing %q, got %q", test.text, test.want, err.Error())
			}
		})
	}
}

// TestMultiReturnParseTree checks the printed form of a multi-variable
// declaration, which is what error messages and Copy use.
func TestMultiReturnParseTree(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{`{{$a, $b := pair}}`, `{{$a, $b := pair}}`},
		{`{{$a,$b,$c:=triple}}`, `{{$a, $b, $c := triple}}`},
		{`{{$a, $b = pair}}`, `{{$a, $b = pair}}`},
		{`{{range $i, $v := .List}}{{end}}`, `{{range $i, $v := .List}}{{end}}`},
		{`{{return}}`, `{{return}}`},
		{`{{loose}}`, `{{loose}}`},
	}
	for _, test := range tests {
		tmpl, err := New("t").Funcs(multiReturnFuncs()).Parse(test.text)
		if err != nil {
			t.Errorf("%s: parse error: %v", test.text, err)
			continue
		}
		if got := tmpl.Root.String(); got != test.want {
			t.Errorf("%s: got %q, want %q", test.text, got, test.want)
		}
		// Copy must keep the tree usable.
		if got := tmpl.Root.Copy().String(); got != test.want {
			t.Errorf("%s: copy got %q, want %q", test.text, got, test.want)
		}
	}
}

// TestMultiReturnNoLooseNeeded makes sure several results work without
// {{loose}}, which only changes the handling of error results.
func TestMultiReturnNoLooseNeeded(t *testing.T) {
	var b strings.Builder
	tmpl := Must(New("t").Funcs(FuncMap{
		"divmod": func(a, b int) (int, int) { return a / b, a % b },
	}).Parse(`{{$q, $r := divmod 7 3}}{{$q}},{{$r}}`))
	if err := tmpl.Execute(&b, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), "2,1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestMultiReturnZeroValue checks that a function with no results can be called
// for its side effects.
func TestMultiReturnZeroValue(t *testing.T) {
	var called int
	tmpl := Must(New("t").Funcs(FuncMap{
		"inc": func() { called++ },
	}).Parse(`{{inc}}{{inc}}`))
	var b strings.Builder
	if err := tmpl.Execute(&b, nil); err != nil {
		t.Fatal(err)
	}
	if called != 2 {
		t.Errorf("function called %d times, want 2", called)
	}
	if b.String() != "" {
		t.Errorf("got %q, want no output", b.String())
	}
}

// TestMultiReturnPanic checks that a panicking function is reported as an error
// rather than crashing the program.
func TestMultiReturnPanic(t *testing.T) {
	tmpl := Must(New("t").Funcs(FuncMap{
		"boom": func() (string, int) { panic(errors.New("kaput")) },
	}).Parse(`{{$a, $b := boom}}`))
	var b strings.Builder
	err := tmpl.Execute(&b, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "kaput") {
		t.Errorf("got %q, want an error mentioning kaput", err)
	}
}

// TestMultiReturnRangeOrder makes sure the map ordering of range is untouched
// by the local copy of the fmtsort code.
func TestMultiReturnRangeOrder(t *testing.T) {
	tmpl := Must(New("t").Parse(`{{range $k, $v := .}}{{$k}}={{$v}} {{end}}`))
	var b strings.Builder
	if err := tmpl.Execute(&b, map[int]string{3: "c", 1: "a", 2: "b"}); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), "1=a 2=b 3=c "; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestMultiReturnNested checks that results flow through nested calls.
func TestMultiReturnNested(t *testing.T) {
	funcs := FuncMap{
		"pair": func() (string, int) { return "x", 42 },
		"wrap": func(s string, n int) string { return fmt.Sprintf("%s:%d", s, n) },
	}
	// The results of a call cannot be spread over the arguments of another
	// call, so they have to go through variables.
	tmpl := Must(New("t").Funcs(funcs).Parse(`{{$s, $n := pair}}{{$s, $n = pair}}{{wrap $s $n}}`))
	var b strings.Builder
	if err := tmpl.Execute(&b, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), "x:42"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
