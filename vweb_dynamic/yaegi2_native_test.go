package vweb_dynamic

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/456vv/x/vweb_dynamic/internal/yaegi2test/lib"
	"github.com/traefik/yaegi/v2/vm"
	"gopkg.in/yaml.v3"
)

// yaegi2TestLibPath 是测试用"第三方库"的 import path（磁盘上没有它的源码）。
const yaegi2TestLibPath = "example.com/lib"

// yaegi2TestLibTable 是测试用第三方库的原生符号表。
func yaegi2TestLibTable() *vm.Package {
	return &vm.Package{
		Path: yaegi2TestLibPath,
		Funcs: map[string]reflect.Value{
			"Greet":    reflect.ValueOf(lib.Greet),
			"Sum":      reflect.ValueOf(lib.Sum),
			"NewStore": reflect.ValueOf(lib.NewStore),
		},
		Types: map[string]reflect.Type{
			"Config":  reflect.TypeOf(lib.Config{}),
			"Tags":    reflect.TypeOf(lib.Tags(nil)),
			"Handler": reflect.TypeOf(lib.Handler(nil)),
			"Namer":   reflect.TypeOf((*lib.Namer)(nil)).Elem(),
			"Store":   reflect.TypeOf(lib.Store{}),
		},
		Vars: map[string]reflect.Value{
			"Debug": reflect.ValueOf(&lib.Debug),
		},
	}
}

// yaegi2TestLibPage 使用第三方库的函数、类型、方法、变量与可变参数。
const yaegi2TestLibPage = `// entryName=Main
package main

import (
	"fmt"

	"example.com/lib"
)

func Main() (string, error) {
	c := lib.Config{Name: "vweb", Port: 80, Tags: lib.Tags{"a", "b"}}
	c.SetName("vweb2")
	s, err := lib.Greet(c.Addr())
	if err != nil {
		return "", err
	}
	st := lib.NewStore()
	st.Put("k", 7)
	var h lib.Handler = func(v string) string { return v + "!" }
	lib.Debug = true
	return fmt.Sprint(s, "/", c.Tags.Join("-"), "/", st.Get("k"), "/", h("x"), "/", lib.Sum(1, 2, 3), "/", lib.Debug), nil
}
`

// yaegi2TestLibPageHost 与上面相同，但不写宿主导出变量（安全模式禁止）。
const yaegi2TestLibPageHost = `// entryName=Main
package main

import (
	"fmt"

	"example.com/lib"
)

func Main() (string, error) {
	c := lib.Config{Name: "vweb", Port: 80, Tags: lib.Tags{"a", "b"}}
	c.SetName("vweb2")
	s, err := lib.Greet(c.Addr())
	if err != nil {
		return "", err
	}
	st := lib.NewStore()
	st.Put("k", 7)
	var h lib.Handler = func(v string) string { return v + "!" }
	return fmt.Sprint(s, "/", c.Tags.Join("-"), "/", st.Get("k"), "/", h("x"), "/", lib.Sum(1, 2, 3), "/", lib.Debug), nil
}
`

// Test_Yaegi2_Native 完全信任模式：第三方库只有原生符号表 + 自动生成的声明桩。
func Test_Yaegi2_Native(t *testing.T) {
	root := t.TempDir()
	yaegi := &Yaegi2{Native: []*Yaegi2Native{{
		Name:  "lib",
		Table: yaegi2TestLibTable(),
	}}}
	defer yaegi.Close()
	yaegi.SetPath(root, "page.go")

	if err := yaegi.ParseText("page.go", yaegi2TestLibPage); err != nil {
		t.Fatal(err)
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello vweb2:80/a-b/7/x!/6/true"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// 声明源码现在由内存 SourceProvider 提供，不再写站点 GoPath 目录。
	stub := filepath.Join(root, "src", "example.com", "lib", yaegi2NativeStubFile)
	if _, err := os.Stat(stub); !os.IsNotExist(err) {
		t.Errorf("声明桩不应写盘: %v", err)
	}

	// 声明桩内容仍然必须与原生类型逐项对齐（生成器本身回归）。
	src, warns, err := yaegi2GenNativeStub(yaegi2TestLibTable(), "lib")
	if err != nil {
		t.Fatalf("gen stub: %v (warns=%v)", err, warns)
	}
	for _, want := range []string{
		"package lib\n",
		"type Config struct {",
		"hidden bool", // 未导出字段：保住字段下标
		"func (x Config) Addr() string",
		"func (x *Config) SetName(string)",
		"type Tags []string",
		"func (x Tags) Join(string) string",
		"type Handler func(string) string",
		"type Namer interface {",
		"var Debug bool",
		"func Greet(a0 string) (string, error)",
		"func Sum(a0 ...int) int",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("声明桩缺少 %q:\n%s", want, src)
		}
	}
}

// Test_Yaegi2_Native_Host 安全模式：同一个原生包（没有 AOT 副本，
// Yaegi2CheckOptions 允许）。
func Test_Yaegi2_Native_Host(t *testing.T) {
	lib.Debug = false
	t.Cleanup(func() { lib.Debug = false })

	root := t.TempDir()
	yaegi := &Yaegi2{
		Host:   &Yaegi2Host{},
		Native: []*Yaegi2Native{{Name: "lib", Table: yaegi2TestLibTable()}},
	}
	defer yaegi.Close()
	yaegi.SetPath(root, "page.go")

	if err := yaegi.ParseText("page.go", yaegi2TestLibPageHost); err != nil {
		t.Fatal(err)
	}
	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello vweb2:80/a-b/7/x!/6/false"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Native_Yaml 真实第三方库端到端：gopkg.in/yaml.v3 只有符号表，
// 声明桩由生成器产出（含 Node 的字段、接口、Decoder/Encoder 的未导出字段）。
func Test_Yaegi2_Native_Yaml(t *testing.T) {
	table := &vm.Package{
		Path: "gopkg.in/yaml.v3",
		Funcs: map[string]reflect.Value{
			"Marshal":    reflect.ValueOf(yaml.Marshal),
			"Unmarshal":  reflect.ValueOf(yaml.Unmarshal),
			"NewDecoder": reflect.ValueOf(yaml.NewDecoder),
			"NewEncoder": reflect.ValueOf(yaml.NewEncoder),
		},
		Types: map[string]reflect.Type{
			"Node":      reflect.TypeOf(yaml.Node{}),
			"Kind":      reflect.TypeOf(yaml.Kind(0)),
			"Style":     reflect.TypeOf(yaml.Style(0)),
			"Decoder":   reflect.TypeOf(yaml.Decoder{}),
			"Encoder":   reflect.TypeOf(yaml.Encoder{}),
			"TypeError": reflect.TypeOf(yaml.TypeError{}),
		},
	}

	const page = `// entryName=Main
package main

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

type T struct {
	Name string ` + "`yaml:\"name\"`" + `
	N    int    ` + "`yaml:\"n\"`" + `
}

func Main() (string, error) {
	b, err := yaml.Marshal(T{Name: "vweb", N: 7})
	if err != nil {
		return "", err
	}
	var t2 T
	if err := yaml.Unmarshal(b, &t2); err != nil {
		return "", err
	}
	var n yaml.Node
	if err := yaml.Unmarshal([]byte("a: 1"), &n); err != nil {
		return "", err
	}
	return fmt.Sprint(string(b), "->", t2.Name, t2.N, "/", n.Kind, "/", len(n.Content)), nil
}
`
	root := t.TempDir()
	yaegi := &Yaegi2{Native: []*Yaegi2Native{{Table: table}}}
	defer yaegi.Close()
	yaegi.SetPath(root, "page.go")
	if err := yaegi.ParseText("page.go", page); err != nil {
		t.Fatal(err)
	}
	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "name: vweb\n\"n\": 7\n->vweb7/1/1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Native_FromExports v1 的 interp.Exports（yaegi_lib.Symbols）
// 能直接转成 v2 的原生符号表：函数、类型、变量、常量。
func Test_Yaegi2_Native_FromExports(t *testing.T) {
	exports := map[string]map[string]reflect.Value{
		"example.com/lib/lib": {
			"Greet":  reflect.ValueOf(lib.Greet),
			"Config": reflect.ValueOf((*lib.Config)(nil)),
			"Debug":  reflect.ValueOf(&lib.Debug).Elem(),
			"Zero":   reflect.ValueOf(lib.Config{Name: "const"}), // 常量形态
		},
	}
	ns := Yaegi2NativeFromExports(exports)
	if len(ns) != 1 {
		t.Fatalf("got %d packages, want 1", len(ns))
	}
	n := ns[0]
	if n.Name != "lib" || n.Table.Path != "example.com/lib" {
		t.Errorf("got name=%q path=%q", n.Name, n.Table.Path)
	}
	if _, ok := n.Table.Funcs["Greet"]; !ok {
		t.Error("Greet 没有进 Funcs")
	}
	if got := n.Table.Types["Config"]; got != reflect.TypeOf(lib.Config{}) {
		t.Errorf("Config 类型不对: %v", got)
	}
	if v, ok := n.Table.Vars["Debug"]; !ok || v.Kind() != reflect.Pointer {
		t.Errorf("Debug 没有进 Vars（或不是指针）: %v %v", v, ok)
	}
	if v, ok := n.Table.Vars["Zero"]; !ok {
		t.Error("常量没有进 Vars 的副本")
	} else if got := v.Elem().Interface().(lib.Config); got.Name != "const" {
		t.Errorf("常量副本的值不对: %+v", got)
	}
}

// Test_Yaegi2_Native_KeepsSource 目录里已有源码时：不生成、不覆盖声明桩。
func Test_Yaegi2_Native_KeepsSource(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "src", "example.com", "lib")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	const real = "package lib\n\n// 真源码\n"
	if err := os.WriteFile(filepath.Join(dir, "lib.go"), []byte(real), 0o666); err != nil {
		t.Fatal(err)
	}

	if err := yaegi2WriteNativeStub(root, yaegi2TestLibTable(), "lib"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, yaegi2NativeStubFile)); !os.IsNotExist(err) {
		t.Errorf("已有源码时不应生成声明桩: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "lib.go")); err != nil || string(got) != real {
		t.Errorf("真源码被改动: %q %v", got, err)
	}
}

// Test_Yaegi2_Native_RefreshStub 符号表变了要重写声明桩（上次生成的桩不能被
// 当成"已有源码"而跳过）。
func Test_Yaegi2_Native_RefreshStub(t *testing.T) {
	root := t.TempDir()
	stub := filepath.Join(root, "src", "example.com", "lib", yaegi2NativeStubFile)

	if err := yaegi2WriteNativeStub(root, yaegi2TestLibTable(), "lib"); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}

	// 追加一个函数后再生成：桩应当跟着变
	table := yaegi2TestLibTable()
	table.Funcs["Sum2"] = reflect.ValueOf(lib.Sum)
	if err := yaegi2WriteNativeStub(root, table, "lib"); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) == string(second) {
		t.Error("符号表变了，声明桩却没有更新")
	}
	if !strings.Contains(string(second), "func Sum2(") {
		t.Errorf("新的函数没有写进声明桩:\n%s", second)
	}
}

// Test_Yaegi2_GenNativeStub 生成器本身：包名能从 reflect 名字推断、输出是
// 合法 Go、可重复（稳定）。
func Test_Yaegi2_GenNativeStub(t *testing.T) {
	table := yaegi2TestLibTable()
	if got, want := yaegi2NativePkgName(table), "lib"; got != want {
		t.Errorf("包名推断: got %q, want %q", got, want)
	}

	src, warns, err := yaegi2GenNativeStub(table, "lib")
	if err != nil {
		t.Fatalf("%v (warns=%v)", err, warns)
	}
	if len(warns) != 0 {
		t.Errorf("unexpected warnings: %v", warns)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "stub.go", src, parser.ParseComments); err != nil {
		t.Fatalf("生成的声明桩不是合法 Go: %v\n%s", err, src)
	}
	again, _, err := yaegi2GenNativeStub(table, "lib")
	if err != nil {
		t.Fatal(err)
	}
	if src != again {
		t.Error("生成结果不稳定（两次不同）")
	}
}

// Test_Yaegi2_Native_ModesOverride Yaegi2.Modes 优先于 Native 的隐含 ModeNative：
// 设成 ModeInterp 后走源码解释（这里只有声明桩，所以载入失败）。
func Test_Yaegi2_Native_ModesOverride(t *testing.T) {
	root := t.TempDir()
	yaegi := &Yaegi2{
		Native: []*Yaegi2Native{{Name: "lib", Table: yaegi2TestLibTable()}},
		Modes:  map[string]vm.Mode{yaegi2TestLibPath: vm.ModeInterp},
	}
	defer yaegi.Close()
	yaegi.SetPath(root, "page.go")

	err := yaegi.ParseText("page.go", yaegi2TestLibPage)
	if err == nil {
		t.Fatal("want error (解释执行需要源码), got nil")
	}
	if !strings.Contains(err.Error(), "example.com/lib") {
		t.Errorf("got %v, want an error about example.com/lib", err)
	}
}
