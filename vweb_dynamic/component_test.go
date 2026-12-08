package vweb_dynamic

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/samyfodil/wazy"
	waziwasi "github.com/samyfodil/wazy/imports/wasip2"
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

// Test_component_Batch 覆盖组件形态的**批量取数**（env 的 tf-root-json / tf-root-i64）：
//
//	render      → tf-root-json 一次拿整段 JSON
//	render-i64  → tf-root-i64 一次拿 list<s64>（fixture 把原始字节当字符串返回）
//
// fixture: testdata/wwwroot/wazy/template-batch.wat → template-batch.wasm
func Test_component_Batch(t *testing.T) {
	const fixture = "testdata/wwwroot/wazy/template-batch.wasm"
	if _, err := os.Stat(fixture); err != nil {
		t.Skipf("%s 不存在（需要 wasm-tools 生成），跳过组件批量取数测试", fixture)
	}

	var w Wazy
	w.RootAsFirstArg = true
	w.SetPath("testdata/wwwroot/", fixture)
	if err := w.ParseFile(fixture); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	root := &tinyGoPage{Title: "T", Items: []int{1, 2, 3}}

	// render：tf-root-json(root, "Items") → "[1,2,3]"
	var out bytes.Buffer
	if err := w.Execute("render", &out, root); err != nil {
		t.Fatalf("execute render: %v", err)
	}
	if got, want := out.String(), "[1,2,3]"; got != want {
		t.Fatalf("render = %q, want %q", got, want)
	}

	// render-i64：tf-root-i64(root, "Items") → list<s64>，fixture 原样返回字节
	out.Reset()
	if err := w.Execute("render-i64", &out, root); err != nil {
		t.Fatalf("execute render-i64: %v", err)
	}
	raw := out.Bytes()
	if len(raw) != 3*8 {
		t.Fatalf("render-i64 长度 = %d, want 24（3 个 int64）", len(raw))
	}
	for i, want := range []int64{1, 2, 3} {
		if got := int64(binary.LittleEndian.Uint64(raw[i*8:])); got != want {
			t.Fatalf("render-i64[%d] = %d, want %d", i, got, want)
		}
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

// componentHTTPWasm 是导出 wasi:http/incoming-handler 的组件 fixture，
// 由同目录的 Go 源码编出来（见 testdata/wwwroot/wazy/http-incoming/readme.md）：
// 每次请求把 method + path-with-query 写成 text/plain 200 响应体
// "method=Method::<M> path=<pathQ>\n"。
const componentHTTPWasm = "testdata/wwwroot/wazy/http-incoming.wasm"

// Test_component_ExecuteHTTP 断言把组件当 net/http.Handler 用：
// ExecuteHTTP 驱动 guest 的 wasi:http/incoming-handler 并回写响应。
// 表驱动覆盖 method / path-with-query 原样穿过 ABI（含 query、空路径）。
func Test_component_ExecuteHTTP(t *testing.T) {
	if _, err := os.Stat(componentHTTPWasm); err != nil {
		t.Skipf("%s 不存在，跳过", componentHTTPWasm)
	}

	var w Wazy
	w.SetPath("testdata/wwwroot/", componentHTTPWasm)
	if err := w.ParseFile(componentHTTPWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	cases := []struct {
		method, target, want string
	}{
		{"GET", "/greet?name=wazy", "method=Method::Get path=/greet?name=wazy\n"},
		{"GET", "/", "method=Method::Get path=/\n"},
		{"POST", "/a/b/c", "method=Method::Post path=/a/b/c\n"},
		{"DELETE", "/x?y=2&z=3", "method=Method::Delete path=/x?y=2&z=3\n"},
		{"PUT", "/p", "method=Method::Put path=/p\n"},
		{"PATCH", "/patch", "method=Method::Patch path=/patch\n"},
	}
	for _, tc := range cases {
		// 同一个 *Wazy 反复调用：每次一个独立实例。
		for i := 0; i < 2; i++ {
			rec := httptest.NewRecorder()
			if err := w.ExecuteHTTP(rec, httptest.NewRequest(tc.method, tc.target, nil)); err != nil {
				t.Fatalf("%s %s #%d: %v", tc.method, tc.target, i, err)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: status = %d, want 200", tc.method, tc.target, rec.Code)
			}
			if ct := rec.Header().Get("content-type"); ct != "text/plain" {
				t.Fatalf("%s %s: content-type = %q, want text/plain", tc.method, tc.target, ct)
			}
			if got := rec.Body.String(); got != tc.want {
				t.Fatalf("%s %s: body = %q, want %q", tc.method, tc.target, got, tc.want)
			}
		}
	}

	// 覆盖 wazy 的 http.Handler 用法（带 body 的 POST）。
	h := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if err := w.ExecuteHTTP(rw, r); err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
		}
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/handler?q=1", strings.NewReader("x")))
	if got, want := rec.Body.String(), "method=Method::Post path=/handler?q=1\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// Test_component_ExecuteHTTP_preconditions 覆盖 ExecuteHTTP 的三个前置错误：
// 未 Parse、core module 在写响应之前返回。
func Test_component_ExecuteHTTP_preconditions(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)

	var zero Wazy
	if err := zero.ExecuteHTTP(rec, req); !errors.Is(err, errTemplateNotParse) {
		t.Fatalf("未 Parse: err = %v, want %v", err, errTemplateNotParse)
	}
	if err := zero.ExecuteHTTP(nil, req); err == nil {
		t.Fatal("nil writer 必须报错")
	}
	if err := zero.ExecuteHTTP(rec, nil); err == nil {
		t.Fatal("nil request 必须报错")
	}

	// core module：没有 incoming-handler 一说。
	if _, err := os.Stat(wazyTestWasm); err == nil {
		var core Wazy
		core.SetPath("testdata/wwwroot/", "wazero/add.wasm")
		if err := core.ParseFile("testdata/wwwroot/wazero/add.wasm"); err != nil {
			t.Fatalf("parse core module: %v", err)
		}
		defer core.Close()
		if err := core.ExecuteHTTP(rec, req); !errors.Is(err, errHTTPNotComponent) {
			t.Fatalf("core module: err = %v, want %v", err, errHTTPNotComponent)
		}
	}

	// 组件但没开 ComponentHTTP。
	componentAvailable(t)
	var w Wazy
	w.ComponentNetwork = ComponentNetworkDeny
	w.SetPath("testdata/wwwroot/", componentWasm)
	if err := w.ParseFile(componentWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()
	if err := w.ExecuteHTTP(rec, req); !errors.Is(err, errHTTPDisabled) {
		t.Fatalf("未开 ComponentHTTP: err = %v, want %v", err, errHTTPDisabled)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("前置错误不应写响应体，got %q", rec.Body.String())
	}
}

// Test_component_WASITweak 覆盖 WASI 逃生口：
// 钩子能看到具名字段生成的默认值（stdio 已兜底为非 nil、FS 已挂 rootPath），
// 并能覆盖任意字段（这里把 stdout 从 io.Discard 换成 buffer）。
func Test_component_WASITweak(t *testing.T) {
	if _, err := os.Stat(componentStdoutWasm); err != nil {
		t.Skipf("%s 不存在，跳过", componentStdoutWasm)
	}

	var stdout bytes.Buffer
	var seen waziwasi.WASIConfig
	var w Wazy
	w.RootAsFirstArg = true
	w.ComponentInitialCWD = "/work"
	w.ComponentMaxResponseBytes = 1 << 20
	w.ComponentEnv = []string{"FOO=bar"}
	w.ComponentWASITweak = func(cfg *waziwasi.WASIConfig) {
		seen = *cfg
		cfg.Stdout = &stdout // 覆盖默认的 io.Discard
	}
	w.SetPath("testdata/wwwroot/", componentStdoutWasm)
	if err := w.ParseFile(componentStdoutWasm); err != nil {
		t.Fatalf("parse component: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("render", &out, &tinyGoPage{Title: "<Hello>"}); err != nil {
		t.Fatalf("execute: %v", err)
	}

	// 钩子看到的默认值
	if seen.InitialCWD != "/work" {
		t.Errorf("InitialCWD = %q, want /work", seen.InitialCWD)
	}
	if seen.MaxResponseBytes != 1<<20 {
		t.Errorf("MaxResponseBytes = %d, want %d", seen.MaxResponseBytes, 1<<20)
	}
	if len(seen.Env) != 1 || seen.Env[0] != "FOO=bar" {
		t.Errorf("Env = %v, want [FOO=bar]", seen.Env)
	}
	if seen.Stdout == nil || seen.Stderr == nil {
		t.Error("stdio 在钩子执行前应已兜底为非 nil（io.Discard）")
	}
	if seen.FS == nil {
		t.Error("rootPath 应已挂到 FS（钩子执行前）")
	}

	// 钩子覆盖生效：guest 写 stdout 落到被覆盖的 writer。
	if got, want := stdout.String(), "<Hello>"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := out.String(), "<Hello>"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// Test_component_NetworkPolicy 校验组件形态的 wasi:sockets 策略：
// 零值 Auto 按页面名约定（sandboxie 页面禁止真实网络），Allow/Deny 强制覆盖；
// 并且 ComponentWASITweak 在策略之后调用，仍能翻回去。
//
// 这里只调 componentWASIConfig()，不起 guest，所以不需要 wasm fixture。
func Test_component_NetworkPolicy(t *testing.T) {
	cases := []struct {
		name  string
		mode  ComponentNetworkMode
		page  string
		wantT bool
	}{
		{"auto/普通页面", ComponentNetworkAuto, "wazy/add.wasm", true},
		{"auto/空 pagePath", ComponentNetworkAuto, "", true},
		{"auto/文件名带 sandboxie", ComponentNetworkAuto, "wazy/sandboxie.wasm", false},
		{"auto/大小写", ComponentNetworkAuto, "wazy/SANDBOXIE.wasm", false},
		{"auto/目录名带 sandboxie", ComponentNetworkAuto, "sandboxie/hello.wasm", false},
		{"auto/Windows 分隔符", ComponentNetworkAuto, `wazy\sandboxie.wasm`, false},
		{"auto/前导斜杠", ComponentNetworkAuto, "/wazy/sandboxie-x/add.wasm", false},
		{"allow/沙箱页也放行", ComponentNetworkAllow, "wazy/sandboxie.wasm", true},
		{"deny/普通页面也禁止", ComponentNetworkDeny, "wazy/add.wasm", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var w Wazy
			w.ComponentNetwork = c.mode
			w.SetPath("testdata/wwwroot/", c.page)
			cfg := w.componentWASIConfig()
			if cfg.AllowTCP != c.wantT || cfg.AllowUDP != c.wantT {
				t.Fatalf("AllowTCP=%v AllowUDP=%v, want %v/%v",
					cfg.AllowTCP, cfg.AllowUDP, c.wantT, c.wantT)
			}
		})
	}

	t.Run("tweak 在策略之后", func(t *testing.T) {
		var w Wazy // Auto + 沙箱页 → 默认禁止
		w.SetPath("testdata/wwwroot/", "wazy/sandboxie.wasm")
		w.ComponentWASITweak = func(cfg *waziwasi.WASIConfig) {
			cfg.AllowTCP = true // 显式翻回去
		}
		cfg := w.componentWASIConfig()
		if !cfg.AllowTCP || cfg.AllowUDP {
			t.Fatalf("AllowTCP=%v AllowUDP=%v, want true/false（钩子只改了 TCP）",
				cfg.AllowTCP, cfg.AllowUDP)
		}
	})

	// 组件形态默认不再「一律禁止网络」：普通页面 AllowTCP/AllowUDP 均为 true，
	// 与 core 形态（wasip2 host 始终注册 wasi:sockets）保持一致。
	t.Run("默认放行", func(t *testing.T) {
		var w Wazy
		cfg := w.componentWASIConfig()
		if !cfg.AllowTCP || !cfg.AllowUDP {
			t.Fatalf("AllowTCP=%v AllowUDP=%v, want true/true", cfg.AllowTCP, cfg.AllowUDP)
		}
		if cfg.HTTPClient != nil {
			t.Error("放行时不应替换 HTTPClient（nil = wazy 用 http.DefaultClient）")
		}
	})

	// 禁止联网时 wasi:http/outgoing-handler 也必须一起掐掉，
	// 否则 EnableHTTP 会绕过 AllowTCP/AllowUDP 直接出网。
	t.Run("禁止时 outgoing HTTP 也被拦截", func(t *testing.T) {
		var w Wazy
		w.SetPath("testdata/wwwroot/", "wazy/sandboxie.wasm")
		cfg := w.componentWASIConfig()
		if cfg.AllowTCP || cfg.AllowUDP {
			t.Fatalf("AllowTCP=%v AllowUDP=%v, want false/false", cfg.AllowTCP, cfg.AllowUDP)
		}

		if cfg.HTTPClient == nil || cfg.HTTPClient.Transport == nil {
			t.Fatal("禁止联网时应注入拒绝出网的 HTTPClient")
		}
		if _, err := cfg.HTTPClient.Get("http://127.0.0.1:1/"); !errors.Is(err, errComponentNetworkDenied) {
			t.Fatalf("outgoing err = %v, want errComponentNetworkDenied", err)
		}
	})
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
