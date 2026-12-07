package vweb_dynamic

import (
	"bytes"
	"os"
	"testing"
)

// p2GuestWasm 是 TinyGo 用 **wasip2 目标** 编出来的 core module（不是 component）：
// 它导入 wasi:io / clocks / random / filesystem / cli @0.2.12 + env.tf_*，
// 用来真机验证移植过来的 wasip2.Host（含 wasi:cli 最小实现）。
//
// 构建方式（TinyGo 0.45 + Binaryen 134）：
//
//	set WASMOPT=I:\Goo\binaryen\bin\wasm-opt.exe
//	set PATH=I:\Goo\binaryen\bin;%PATH%
//
//	# 关键：wasip2 目标默认会调 `wasm-tools component new` 生成组件，
//	# 而组件不允许裸 `env` 导入。这里复制 target JSON 并去掉 wit-package/wit-world，
//	# 让 TinyGo 停在「core module」阶段。
//	#   %TEMP%\wasip2-core.json = D:\tinygo\targets\wasip2.json 去掉两个 wit 字段
//	tinygo build -no-debug -o render_wasip2.wasm -target=%TEMP%\wasip2-core.json \
//	    testdata/wwwroot/wazy/general.go
//
// 文件缺失时测试自动跳过。
const p2GuestWasm = "testdata/wwwroot/wazy/render_wasip2.wasm"

func p2GuestAvailable(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(p2GuestWasm); err != nil {
		t.Skipf("%s 不存在（需要 TinyGo + Binaryen + 去掉 wit 字段的 wasip2 target），跳过", p2GuestWasm)
	}
}

// Test_realGuest_wasip2 在真实 wasip2 core module 上验证移植的 WASIp2 host：
// wasi:io/streams、wasi:clocks、wasi:filesystem/preopens、wasi:cli（本仓库新增的最小实现）
// 以及 env.tf_* 桥都必须工作，guest 才能实例化并渲染。
//
// 每条后端用**独立的 root 对象**，避免前者改字段影响后者。
func Test_realGuest_wasip2(t *testing.T) {
	p2GuestAvailable(t)

	old, existed := TemplateFunc["Get"]
	TemplateFunc["Get"] = func(key string) any { return nil }
	defer func() {
		if existed {
			TemplateFunc["Get"] = old
			return
		}
		delete(TemplateFunc, "Get")
	}()

	newRoot := func() *tinyGoPage {
		return &tinyGoPage{
			Title: "<Hello>",
			Items: []int{1, 2, 3},
			Meta:  map[string]any{"lang": "en"},
			Tags:  []string{"a", "b"},
		}
	}

	const wantBody = "<h1><Hello></h1><p>items: 3</p>"

	t.Run("wazero", func(t *testing.T) {
		var w Wazero
		w.RootAsFirstArg = true
		w.SetPath("testdata/wwwroot/", p2GuestWasm)
		if err := w.ParseFile(p2GuestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		root := newRoot()
		var out bytes.Buffer
		if err := w.Execute("Main", &out, root); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != wantBody {
			t.Fatalf("body = %q, want %q", out.String(), wantBody)
		}
		checkP2RootMutations(t, root)
	})

	t.Run("wazy", func(t *testing.T) {
		var w Wazy
		w.RootAsFirstArg = true
		w.SetPath("testdata/wwwroot/", p2GuestWasm)
		if err := w.ParseFile(p2GuestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		root := newRoot()
		var out bytes.Buffer
		if err := w.Execute("Main", &out, root); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != wantBody {
			t.Fatalf("body = %q, want %q", out.String(), wantBody)
		}
		checkP2RootMutations(t, root)
	})
}

// checkP2RootMutations 校验 guest 通过 tf_root_set_path / tf_root_call 改到的字段。
func checkP2RootMutations(t *testing.T, root *tinyGoPage) {
	t.Helper()
	if root.Title != "from-wazy" {
		t.Errorf("root.Title = %q, want from-wazy (tf_root_call)", root.Title)
	}
	if got := root.Meta["lang"]; got != "zh-CN" {
		t.Errorf("root.Meta[lang] = %v, want zh-CN (tf_root_set_path)", got)
	}
	if len(root.Tags) == 0 || root.Tags[0] != "first" {
		t.Errorf("root.Tags = %v, want [first ...] (tf_root_set_path)", root.Tags)
	}
}

// Test_envChain_p2HostModules 校验 wasi:cli 的 11 个模块在两条后端都注册了
// （版本 0.2.12 —— TinyGo wasip2 产物使用的版本）。
func Test_envChain_p2HostModules(t *testing.T) {
	cliModules := []string{
		"wasi:cli/environment@0.2.12",
		"wasi:cli/exit@0.2.12",
		"wasi:cli/stdin@0.2.12",
		"wasi:cli/stdout@0.2.12",
		"wasi:cli/stderr@0.2.12",
		"wasi:cli/terminal-input@0.2.12",
		"wasi:cli/terminal-output@0.2.12",
		"wasi:cli/terminal-stdin@0.2.12",
		"wasi:cli/terminal-stdout@0.2.12",
		"wasi:cli/terminal-stderr@0.2.12",
	}

	t.Run("wazero", func(t *testing.T) {
		var w Wazero
		if err := w.ParseFile(wazyTestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()
		for _, name := range cliModules {
			if w.runtime.Module(name) == nil {
				t.Errorf("wazero: %s not registered", name)
			}
		}
	})

	t.Run("wazy", func(t *testing.T) {
		var w Wazy
		if err := w.ParseFile(wazyTestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()
		for _, name := range cliModules {
			if w.runtime.Module(name) == nil {
				t.Errorf("wazy: %s not registered", name)
			}
		}
	})
}
