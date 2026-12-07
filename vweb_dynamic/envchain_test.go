package vweb_dynamic

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// envChainWasm 是手工构造的最小 core 模块，用于在**没有 TinyGo 工具链**时
// 端到端验证 env 句柄桥 + 入口返回体解码：
//
//	(module
//	  (import "env" "tf_lookup"    (func $lookup    (param i32 i32) (result i64)))
//	  (import "env" "tf_call"      (func $call      (param i64 i32 i32) (result i64)))
//	  (import "env" "tf_stringify" (func $stringify (param i64 i32 i32) (result i32)))
//	  (memory (export "memory") 1)
//	  (data (i32.const 0) "Echo")          ;; TemplateFunc 名
//	  (func (export "Main") (result i32) (local i64 i64 i32)
//	    (local.set 0 (call $lookup (i32.const 0) (i32.const 4)))          ;; h = tf_lookup("Echo")
//	    (local.set 1 (call $call (local.get 0) (i32.const 0) (i32.const 0))) ;; r = tf_call(h)
//	    (local.set 2 (call $stringify (local.get 1) (i32.const 16) (i32.const 256)))
//	    (i32.store (i32.const 8)  (i32.const 16))   ;; desc.ptr = 16
//	    (i32.store (i32.const 12) (local.get 2))    ;; desc.len = n
//	    (i32.const 8))                              ;; 返回 desc 地址
//	  (func (export "malloc") (param i32) (result i32) (i32.const 1024))
//	  (func (export "free") (param i32)))
//
// 返回单个 i32（desc 地址）走 witgo 的「单指针结果」回退路径：
// 宿主在该地址按 Canonical ABI 读 (ptr,len)，即 guest 渲染好的 body。
var envChainWasm = []byte{
	0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00, // magic + version

	// type section：6 个类型
	0x01, 0x22,
	0x06,
	0x60, 0x02, 0x7F, 0x7F, 0x01, 0x7E, // t0 (i32,i32) -> i64      tf_lookup
	0x60, 0x03, 0x7E, 0x7F, 0x7F, 0x01, 0x7E, // t1 (i64,i32,i32) -> i64  tf_call
	0x60, 0x03, 0x7E, 0x7F, 0x7F, 0x01, 0x7F, // t2 (i64,i32,i32) -> i32  tf_stringify
	0x60, 0x00, 0x01, 0x7F, // t3 () -> i32             Main
	0x60, 0x01, 0x7F, 0x00, // t4 (i32) -> ()           free
	0x60, 0x01, 0x7F, 0x01, 0x7F, // t5 (i32) -> i32          malloc

	// import section：env.tf_lookup / env.tf_call / env.tf_stringify
	0x02, 0x32,
	0x03,
	0x03, 'e', 'n', 'v', 0x09, 't', 'f', '_', 'l', 'o', 'o', 'k', 'u', 'p', 0x00, 0x00,
	0x03, 'e', 'n', 'v', 0x07, 't', 'f', '_', 'c', 'a', 'l', 'l', 0x00, 0x01,
	0x03, 'e', 'n', 'v', 0x0C, 't', 'f', '_', 's', 't', 'r', 'i', 'n', 'g', 'i', 'f', 'y', 0x00, 0x02,

	// function section：Main / malloc / free
	0x03, 0x04, 0x03, 0x03, 0x05, 0x04,

	// memory section：1 页
	0x05, 0x03, 0x01, 0x00, 0x01,

	// export section：memory / Main(3) / malloc(4) / free(5)
	0x07, 0x21, 0x04,
	0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00,
	0x04, 'M', 'a', 'i', 'n', 0x00, 0x03,
	0x06, 'm', 'a', 'l', 'l', 'o', 'c', 0x00, 0x04,
	0x04, 'f', 'r', 'e', 'e', 0x00, 0x05,

	// code section
	0x0A, 0x3E, 0x03,
	// Main：locals = 2×i64 (h, r) + 1×i32 (n)
	0x33, 0x02, 0x02, 0x7E, 0x01, 0x7F,
	0x41, 0x00, // i32.const 0
	0x41, 0x04, // i32.const 4        ("Echo" 长度)
	0x10, 0x00, // call tf_lookup
	0x21, 0x00, // local.set 0
	0x20, 0x00, // local.get 0
	0x41, 0x00, // i32.const 0        (args ptr)
	0x41, 0x00, // i32.const 0        (args len)
	0x10, 0x01, // call tf_call
	0x21, 0x01, // local.set 1
	0x20, 0x01, // local.get 1
	0x41, 0x10, // i32.const 16       (out ptr)
	0x41, 0x80, 0x02, // i32.const 256      (out cap)
	0x10, 0x02, // call tf_stringify
	0x21, 0x02, // local.set 2
	0x41, 0x08, // i32.const 8        (desc.ptr 地址)
	0x41, 0x10, // i32.const 16
	0x36, 0x02, 0x00, // i32.store
	0x41, 0x0C, // i32.const 12       (desc.len 地址)
	0x20, 0x02, // local.get 2
	0x36, 0x02, 0x00, // i32.store
	0x41, 0x08, // i32.const 8        (返回 desc 地址)
	0x0B, // end
	// malloc：固定返回 1024（本测试不真正分配）
	0x05, 0x00, 0x41, 0x80, 0x08, 0x0B,
	// free：空函数
	0x02, 0x00, 0x0B,

	// data section："Echo"
	0x0B, 0x0A, 0x01, 0x00, 0x41, 0x00, 0x0B, 0x04,
	'E', 'c', 'h', 'o',
}

// Test_envChain 端到端验证：guest 通过 env 桥 lookup→call→stringify 渲染，
// 并把 body 以 (ptr,len) 描述符返回给宿主。两条后端跑同一份 wasm。
func Test_envChain(t *testing.T) {
	const want = "hi-from-template"

	old, existed := TemplateFunc["Echo"]
	TemplateFunc["Echo"] = func() string { return want }
	defer func() {
		if existed {
			TemplateFunc["Echo"] = old
			return
		}
		delete(TemplateFunc, "Echo")
	}()

	t.Run("wazero", func(t *testing.T) {
		var w Wazero
		if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("Main", &out); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != want {
			t.Fatalf("body = %q, want %q", out.String(), want)
		}
	})

	t.Run("wazy", func(t *testing.T) {
		var w Wazy
		if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("Main", &out); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != want {
			t.Fatalf("body = %q, want %q", out.String(), want)
		}
	})
}

// Test_envChain_LastError 覆盖失败路径：TemplateFunc 不存在时，
// guest 的 tf_lookup 返回 0，tf_stringify 拿到无效句柄会写 tf_last_error。
// 这里只验证宿主不 panic 且 Execute 仍返回成功（body 为空）。
func Test_envChain_LastError(t *testing.T) {
	old, existed := TemplateFunc["Echo"]
	delete(TemplateFunc, "Echo")
	defer func() {
		if existed {
			TemplateFunc["Echo"] = old
		}
	}()

	var w Wazy
	if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	err := w.Execute("Main", &out)
	if err != nil {
		// guest 里 n=0 → desc.len=0 → body 为空；不应报错。
		t.Fatalf("execute: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("body = %q, want empty", out.String())
	}
}

// Test_envChain_ContextCancel 覆盖 wazy 的 ctx 取消路径：取消后 Execute 返回
// 可 errors.Is 到 context.Canceled 的错误，且不 panic。
func Test_envChain_ContextCancel(t *testing.T) {
	old, existed := TemplateFunc["Echo"]
	TemplateFunc["Echo"] = func() string { return strings.Repeat("x", 8) }
	defer func() {
		if existed {
			TemplateFunc["Echo"] = old
			return
		}
		delete(TemplateFunc, "Echo")
	}()

	var w Wazy
	if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := w.ExecuteContext(ctx, "Main", &out); err == nil {
		t.Fatal("want error for cancelled context")
	}
}
