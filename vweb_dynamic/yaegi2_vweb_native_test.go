//go:build yaegi_lib

package vweb_dynamic

import (
	"reflect"
	"testing"

)

type yaegi2WrapIface interface{ Do() }

type yaegi2WrapImpl struct {
	IValue any
	WDo    func()
}

func (w yaegi2WrapImpl) Do() { w.WDo() }

// Test_Yaegi2NativeFromExports_Wrappers v1 的 "_X" 包装器应进入 Package.Wrappers，
// 而不是成为 Types 里的 `_X` 并导致声明桩 import yaegi_lib。
func Test_Yaegi2NativeFromExports_Wrappers(t *testing.T) {
	exports := map[string]map[string]reflect.Value{
		"example.com/lib/lib": {
			"Thing":  reflect.ValueOf((*yaegi2WrapImpl)(nil)),
			"_Thing": reflect.ValueOf((*yaegi2WrapImpl)(nil)),
		},
	}
	ns := Yaegi2NativeFromExports(exports)
	if len(ns) != 1 {
		t.Fatalf("got %d packages, want 1", len(ns))
	}
	p := ns[0].Table
	if _, ok := p.Types["_Thing"]; ok {
		t.Errorf("Types 不应包含 _Thing: %v", p.Types)
	}
	if got := p.Wrappers["Thing"]; got != reflect.TypeOf(yaegi2WrapImpl{}) {
		t.Errorf("Wrappers[Thing] = %v, want %v", got, reflect.TypeOf(yaegi2WrapImpl{}))
	}
}
