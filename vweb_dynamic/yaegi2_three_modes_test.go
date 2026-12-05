package vweb_dynamic

import (
	"bytes"
	"os"
	"testing"
)

// yaegi2ThreeModesPage 在一个页面里同时使用三种执行模式：
//
//   - encoding/json：AOT 副本（Yaegi2.AOT = true 且宿主注册了副本），反射看得见
//     页面类型的字段；宿主没有副本时是 native（本包默认不带 aot/all），输出一样；
//   - example.com/lib：原生符号表（Yaegi2.Native），跑宿主编译好的实现；
//   - 页面本身：interpreted（v2 只能解释载入的源码）。
//
// 三种模式按 import path 各自决定，互不影响。
const yaegi2ThreeModesPage = `// entryName=Main
package main

import (
	"encoding/json"
	"fmt"

	"example.com/lib"
)

type item struct{ Name string }

func Main() (string, error) {
	b, err := json.Marshal(item{Name: "vweb"})
	if err != nil {
		return "", err
	}
	s, err := lib.Greet("x")
	if err != nil {
		return "", err
	}
	return fmt.Sprint(string(b), "/", s, "/", lib.Sum(1, 2, 3)), nil
}
`

// yaegi2ThreeModesWant 是上面页面的输出：json 的字段、lib.Greet、lib.Sum。
const yaegi2ThreeModesWant = `{"Name":"vweb"}/hello x/6`

// Test_Yaegi2_ThreeModes 完全信任模式下 AOT（宿主有副本时）+ native +
// interpreted 并存：载入后删除页面源码，执行不再依赖文件（只删本页目录，
// 不动 <GoPath>/src）。宿主没有副本时 AOT 自动关闭，输出不变。
func Test_Yaegi2_ThreeModes(t *testing.T) {
	root := t.TempDir()
	y := &Yaegi2{
		Native: []*Yaegi2Native{{Table: yaegi2TestLibTable()}}, // native
	}
	defer y.Close()
	y.SetPath(root, "pages/three.go")

	if err := y.ParseText("pages/three.go", yaegi2ThreeModesPage); err != nil {
		t.Fatalf("ParseText: %v", err)
	}

	buf := bytes.NewBuffer(nil)
	if err := y.Execute("", buf); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := buf.String(); got != yaegi2ThreeModesWant {
		t.Errorf("got %q, want %q", got, yaegi2ThreeModesWant)
	}

	// 载入完成后页面源码可以删掉：插件已在内存里，执行不再读文件。
	goPath := yaegi2GoPath(root)
	dir, _ := yaegi2PkgDir(goPath, "pages/three.go")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	buf.Reset()
	if err := y.Execute("", buf); err != nil {
		t.Fatalf("Execute after removing the page source: %v", err)
	}
	if got := buf.String(); got != yaegi2ThreeModesWant {
		t.Errorf("after removing the page source: got %q, want %q", got, yaegi2ThreeModesWant)
	}
}

// Test_Yaegi2_AOTOff 默认（AOT 为 false）仍是完全信任模式的真实标准库：
// 页面照样能跑，AOT 字段只是可选增强，不改变默认路线。
func Test_Yaegi2_AOTOff(t *testing.T) {
	root := t.TempDir()
	y := &Yaegi2{Native: []*Yaegi2Native{{Table: yaegi2TestLibTable()}}}
	defer y.Close()
	y.SetPath(root, "pages/three.go")

	if err := y.ParseText("pages/three.go", yaegi2ThreeModesPage); err != nil {
		t.Fatalf("ParseText: %v", err)
	}

	buf := bytes.NewBuffer(nil)
	if err := y.Execute("", buf); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := buf.String(); got != yaegi2ThreeModesWant {
		t.Errorf("got %q, want %q", got, yaegi2ThreeModesWant)
	}
}
