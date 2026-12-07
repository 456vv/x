package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/samyfodil/wazy"
)

// componentWasm 是 component 形态的 fixture：源码 testdata/wwwroot/wazy/template.wat，
// WIT 契约见 wit/vweb-dynamic.wit。构建：
//
//	wasm-tools component embed wit -w template testdata/wwwroot/wazy/template.wat -o embedded.wasm
//	wasm-tools component new embedded.wasm -o testdata/wwwroot/wazy/template.wasm
const componentWasm = "testdata/wwwroot/wazy/template.wasm"

func componentAvailable(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(componentWasm); err != nil {
		t.Skipf("%s 不存在（需要 wasm-tools 生成），跳过组件测试", componentWasm)
	}
}

// Test_component_Execute 端到端验证组件形态：
// guest 通过 vweb:dynamic/env 的 tf-root-get-path + tf-stringify 渲染，
// 返回 WIT string（不再是 (ptr,len)），宿主写入 out。
func Test_component_Execute(t *testing.T) {
	componentAvailable(t)

	var w Wazy
	w.RootAsFirstArg = true
	w.SetPath("testdata/wwwroot/", componentWasm)
	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	root := &tinyGoPage{
		Title: "<Hello>",
		Items: []int{1, 2, 3},
		Meta:  map[string]any{"lang": "en"},
		Tags:  []string{"a", "b"},
	}
	var out bytes.Buffer
	if err := w.Execute("render", &out, root); err != nil {
		t.Fatalf("execute: %v", err)
	}
	// fixture 的 render 返回 tf-stringify(tf-root-get-path(root, "Title"))
	if want := "<Hello>"; out.String() != want {
		t.Fatalf("body = %q, want %q", out.String(), want)
	}
}

// Test_component_NoRoot 覆盖「不传 root」：fixture 返回空串。
func Test_component_NoRoot(t *testing.T) {
	componentAvailable(t)

	var w Wazy
	w.RootAsFirstArg = true
	w.SetPath("testdata/wwwroot/", componentWasm)
	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("render", &out); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("body = %q, want empty", out.String())
	}
}

// Test_component_ReParse 覆盖组件形态的可重入与 Close 幂等。
func Test_component_ReParse(t *testing.T) {
	componentAvailable(t)

	var w Wazy
	w.RootAsFirstArg = true
	w.SetPath("testdata/wwwroot/", componentWasm)
	for i := 0; i < 2; i++ {
		if err := w.ParseFile(componentWasm); err != nil {
			t.Fatalf("parse #%d: %v", i, err)
		}
		root := &tinyGoPage{Title: "x"}
		var out bytes.Buffer
		if err := w.Execute("render", &out, root); err != nil {
			t.Fatalf("execute #%d: %v", i, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// Test_component_NotParsed 覆盖未 Parse 就 Execute。
func Test_component_NotParsed(t *testing.T) {
	var w Wazy
	var out bytes.Buffer
	if err := w.Execute("render", &out); !errors.Is(err, errTemplateNotParse) {
		t.Fatalf("want errTemplateNotParse, got %v", err)
	}
}

// Test_wazero_component_rejected 校验 Wazero 对组件的明确拒绝（wazero 无组件模型）。
func Test_wazero_component_rejected(t *testing.T) {
	componentAvailable(t)

	var w Wazero
	err := w.ParseFile(componentWasm)
	if err == nil {
		_ = w.Close()
		t.Fatal("want error for component on Wazero")
	}
	if !strings.Contains(err.Error(), "组件模型") {
		t.Fatalf("error = %v, want mention of 组件模型", err)
	}
}

// Test_component_Exports 覆盖 ComponentInstanceExports：能列出组件的导出名。
func Test_component_Exports(t *testing.T) {
	componentAvailable(t)

	var w Wazy
	w.SetPath("testdata/wwwroot/", componentWasm)
	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	exports, err := w.ComponentInstanceExports(context.Background())
	if err != nil {
		t.Fatalf("exports: %v", err)
	}
	t.Logf("exports = %v", exports)
	if len(exports) != 1 || exports[0] != "render" {
		t.Fatalf("exports = %v, want [render]", exports)
	}
}

// Test_componentTopExports 校验二进制导出段解析：组件能读出顶层导出，
// core module 直接返回 nil。
func Test_componentTopExports(t *testing.T) {
	componentAvailable(t)

	bin, err := os.ReadFile(componentWasm)
	if err != nil {
		t.Fatal(err)
	}
	if got := componentTopExports(bin); len(got) != 1 || got[0] != "render" {
		t.Fatalf("componentTopExports = %v, want [render]", got)
	}
	if got := componentTopExports(envChainWasm); got != nil {
		t.Fatalf("componentTopExports(core) = %v, want nil", got)
	}
}

// Test_component_UnknownExport 覆盖多入口校验：入口名写错时错误里带可用导出列表。
func Test_component_UnknownExport(t *testing.T) {
	componentAvailable(t)

	var w Wazy
	w.SetPath("testdata/wwwroot/", componentWasm)
	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	err := w.Execute("Render", &out) // 故意用大写：WIT 导出是小写 render
	if err == nil {
		t.Fatal("want error for unknown export")
	}
	if !strings.Contains(err.Error(), "没有导出入口") || !strings.Contains(err.Error(), `"Render"`) {
		t.Fatalf("error = %v, want it to explain the missing export", err)
	}
	if !strings.Contains(err.Error(), "render") {
		t.Fatalf("error = %v, want it to hint the default entry render", err)
	}
}

// Test_component_WASIConfig 覆盖组件形态的 WASI 通道可配置（smoke）：
// stdout/stderr/stdin/env/args/FS 全部注入后仍能正常渲染。
func Test_component_WASIConfig(t *testing.T) {
	componentAvailable(t)

	var stdout, stderr bytes.Buffer
	var w Wazy
	w.RootAsFirstArg = true
	w.SetPath("testdata/wwwroot/", componentWasm)
	w.ComponentStdout = &stdout
	w.ComponentStderr = &stderr
	w.ComponentStdin = strings.NewReader("")
	w.ComponentEnv = []string{"FOO=bar"}
	w.ComponentArgs = []string{"--x"}
	w.ComponentFS = wazy.NewFSConfig().WithDirMount("testdata/wwwroot", "/")

	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	root := &tinyGoPage{Title: "cfg"}
	var out bytes.Buffer
	if err := w.Execute("render", &out, root); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if out.String() != "cfg" {
		t.Fatalf("body = %q, want %q", out.String(), "cfg")
	}
	// 该 fixture（template.wasm）不写 stdout，注入的 writer 不应被写入；
	// 「guest 真的写 stdout」由 Test_component_Stdout（template-stdout.wasm）断言。
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Logf("guest wrote stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

// Test_component_CloseOnContextDone 覆盖组件形态的「取消即关闭」开关（只验证不破坏正常调用）。
func Test_component_CloseOnContextDone(t *testing.T) {
	componentAvailable(t)

	var w Wazy
	w.RootAsFirstArg = true
	w.CloseOnContextDone = true
	w.SetPath("testdata/wwwroot/", componentWasm)
	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	root := &tinyGoPage{Title: "ctx"}
	var out bytes.Buffer
	if err := w.Execute("render", &out, root); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if out.String() != "ctx" {
		t.Fatalf("body = %q, want %q", out.String(), "ctx")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out.Reset()
	if err := w.ExecuteContext(ctx, "render", &out, root); err == nil {
		t.Fatal("want error for cancelled context")
	}
}

// componentStdoutWasm 是「会写真实 stdout」的组件 fixture：源码
// testdata/wwwroot/wazy/template-stdout.wat，world 见 wit/vweb-dynamic.wit
// 的 template-stdout（导入 wasi:cli/stdout + wasi:io/streams）。
const componentStdoutWasm = "testdata/wwwroot/wazy/template-stdout.wasm"

// Test_component_Stdout 断言组件形态的 ComponentStdout 通道：
// guest 通过 wasi:cli/stdout.get-stdout + wasi:io/streams 的
// blocking-write-and-flush，把渲染结果原样写进宿主提供的 writer。
func Test_component_Stdout(t *testing.T) {
	if _, err := os.Stat(componentStdoutWasm); err != nil {
		t.Skipf("%s 不存在，跳过", componentStdoutWasm)
	}

	var stdout, stderr bytes.Buffer
	var w Wazy
	w.RootAsFirstArg = true
	w.ComponentStdout = &stdout
	w.ComponentStderr = &stderr
	w.SetPath("testdata/wwwroot/", componentStdoutWasm)
	if err := w.ParseFile(componentStdoutWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	root := &tinyGoPage{Title: "<Hello>"}
	var out bytes.Buffer
	if err := w.Execute("render", &out, root); err != nil {
		t.Fatalf("execute: %v", err)
	}

	if got, want := stdout.String(), "<Hello>"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := out.String(), "<Hello>"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

// Test_isComponentBin 校验 magic 判断。
func Test_isComponentBin(t *testing.T) {
	core := []byte{0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00}
	comp := []byte{0x00, 0x61, 0x73, 0x6D, 0x0D, 0x00, 0x01, 0x00}
	if isComponentBin(core) {
		t.Error("core module misdetected as component")
	}
	if !isComponentBin(comp) {
		t.Error("component not detected")
	}
	if isComponentBin(nil) || isComponentBin([]byte{0x00, 0x61}) {
		t.Error("short input must not be a component")
	}
}
