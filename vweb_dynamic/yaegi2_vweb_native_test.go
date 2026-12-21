//go:build yaegi_lib

package vweb_dynamic

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/456vv/vweb/v3"
)

// Test_Yaegi2_DefaultNativeVweb 复现原 /2.go 场景：页面 import vweb/v3，
// 使用默认原生符号表 + 运行期生成的声明源码（内存提供）完成 Parse/Execute。
func Test_Yaegi2_DefaultNativeVweb(t *testing.T) {
	const page = `// entryName=M
package main

import (
	vweb "github.com/456vv/vweb/v3"
)

func M(T vweb.Doter) any {
	return "xxxx"
}
`
	root := t.TempDir()
	y := new(Yaegi2)
	defer y.Close()
	y.SetPath(root, "2.go")
	if err := y.ParseText("2.go", page); err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	var out bytes.Buffer
	if err := y.Execute("M", &out, &vweb.Dot{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := out.String(); got != "xxxx" {
		t.Fatalf("got %q, want xxxx", got)
	}

	// 声明源码改为内存提供：站点 GoPath 下不应再有自动生成的声明桩/占位文件。
	for _, rel := range []string{
		filepath.Join("src", "github.com", "456vv", "vweb", "v3", yaegi2NativeStubFile),
		filepath.Join("src", "github.com", "456vv", "vweb", "v3", "acme", "autocert", yaegi2PlaceholderStubFile),
		filepath.Join("src", "github.com", "ugorji", "go", "codec", yaegi2PlaceholderStubFile),
	} {
		if _, err := os.Stat(filepath.Join(root, rel)); !os.IsNotExist(err) {
			t.Errorf("不应写盘: %s (%v)", rel, err)
		}
	}
}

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
