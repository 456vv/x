package vweb_dynamic

import (
	"bytes"
	"sync/atomic"
	"testing"
)

// startCountWasm 是手工构造的最小 core 模块，用于验证「_start 只执行一次」。
//
// 结构（WAT 等价描述）：
//
//	(module
//	  (import "env" "tf_lookup" (func $lookup (param i32 i32) (result i64)))
//	  (import "env" "tf_call"   (func $call   (param i64 i32 i32) (result i64)))
//	  (import "env" "tf_drop"   (func $drop   (param i64)))
//	  (memory (export "memory") 1)
//	  (data (i32.const 0) "Counter")
//	  (func (export "_start") (local i64 i64)
//	    (local.set 0 (call $lookup (i32.const 0) (i32.const 7)))    ;; tf_lookup("Counter")
//	    (local.set 1 (call $call (local.get 0) (i32.const 0) (i32.const 0)))
//	    (call $drop (local.get 1)))
//	  (func (export "Main"))
//	  (func (export "malloc") (param i32) (result i32) (i32.const 1024))
//	  (func (export "free") (param i32)))
//
// TemplateFunc["Counter"] 每被调用一次就 +1，因此 Execute 结束后计数即 _start 的执行次数。
// malloc/free 只是让 witgo.NewHost 能找到分配器（本测试的入口不传参，不会真正分配）。
var startCountWasm = []byte{
	0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00, // magic + version

	// type section：6 个类型
	0x01, 0x1E,
	0x06,
	0x60, 0x00, 0x00, // () -> ()
	0x60, 0x02, 0x7F, 0x7F, 0x01, 0x7E, // (i32,i32) -> i64
	0x60, 0x03, 0x7E, 0x7F, 0x7F, 0x01, 0x7E, // (i64,i32,i32) -> i64
	0x60, 0x01, 0x7E, 0x00, // (i64) -> ()
	0x60, 0x01, 0x7F, 0x01, 0x7F, // (i32) -> i32
	0x60, 0x01, 0x7F, 0x00, // (i32) -> ()

	// import section：env.tf_lookup / env.tf_call / env.tf_drop
	0x02, 0x2D,
	0x03,
	0x03, 'e', 'n', 'v', 0x09, 't', 'f', '_', 'l', 'o', 'o', 'k', 'u', 'p', 0x00, 0x01,
	0x03, 'e', 'n', 'v', 0x07, 't', 'f', '_', 'c', 'a', 'l', 'l', 0x00, 0x02,
	0x03, 'e', 'n', 'v', 0x07, 't', 'f', '_', 'd', 'r', 'o', 'p', 0x00, 0x03,

	// function section：_start / Main / malloc / free
	0x03, 0x05, 0x04, 0x00, 0x00, 0x04, 0x05,

	// memory section：1 页
	0x05, 0x03, 0x01, 0x00, 0x01,

	// export section：memory / _start(3) / Main(4) / malloc(5) / free(6)
	0x07, 0x2A, 0x05,
	0x06, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00,
	0x06, '_', 's', 't', 'a', 'r', 't', 0x00, 0x03,
	0x04, 'M', 'a', 'i', 'n', 0x00, 0x04,
	0x06, 'm', 'a', 'l', 'l', 'o', 'c', 0x00, 0x05,
	0x04, 'f', 'r', 'e', 'e', 0x00, 0x06,

	// code section
	0x0A, 0x28, 0x04,
	// _start：2 个 i64 局部变量
	0x1A, 0x01, 0x02, 0x7E,
	0x41, 0x00, // i32.const 0   (数据段起始)
	0x41, 0x07, // i32.const 7   ("Counter" 长度)
	0x10, 0x00, // call tf_lookup
	0x21, 0x00, // local.set 0
	0x20, 0x00, // local.get 0
	0x41, 0x00, // i32.const 0   (args ptr)
	0x41, 0x00, // i32.const 0   (args len)
	0x10, 0x01, // call tf_call
	0x21, 0x01, // local.set 1
	0x20, 0x01, // local.get 1
	0x10, 0x02, // call tf_drop
	0x0B, // end
	// Main：空函数
	0x02, 0x00, 0x0B,
	// malloc：固定返回 1024（本测试不真正分配）
	0x05, 0x00, 0x41, 0x80, 0x08, 0x0B,
	// free：空函数
	0x02, 0x00, 0x0B,

	// data section："Counter"
	0x0B, 0x0D, 0x01, 0x00, 0x41, 0x00, 0x0B, 0x07,
	'C', 'o', 'u', 'n', 't', 'e', 'r',
}

// startExitWasm 是一个 `_start` 里调用 proc_exit(0) 的最小模块：
//
//	(module
//	  (import "wasi_snapshot_preview1" "proc_exit" (func $exit (param i32)))
//	  (func (export "_start") (call $exit (i32.const 0)))
//	  (func (export "Main")))
//
// proc_exit 会关闭模块，用于验证「模块已被 _start 关闭」时的明确报错。
var startExitWasm = []byte{
	0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00, // magic + version

	// type section：2 个类型
	0x01, 0x08,
	0x02,
	0x60, 0x01, 0x7F, 0x00, // (i32) -> ()
	0x60, 0x00, 0x00, // () -> ()

	// import section：wasi_snapshot_preview1.proc_exit
	0x02, 0x24,
	0x01,
	0x16, 'w', 'a', 's', 'i', '_', 's', 'n', 'a', 'p', 's', 'h', 'o', 't', '_',
	'p', 'r', 'e', 'v', 'i', 'e', 'w', '1',
	0x09, 'p', 'r', 'o', 'c', '_', 'e', 'x', 'i', 't', 0x00, 0x00,

	// function section：_start(type 1)
	0x03, 0x02, 0x01, 0x01,

	// export section：_start(1)
	0x07, 0x0A, 0x01,
	0x06, '_', 's', 't', 'a', 'r', 't', 0x00, 0x01,

	// code section
	0x0A, 0x08, 0x01,
	0x06, 0x00, // 无局部变量
	0x41, 0x00, // i32.const 0
	0x10, 0x00, // call proc_exit
	0x0B, // end
}

// Test_StartCalledOnce 验证 wazero 与 wazy 两条路径都只执行一次 _start。
//
// 背景：两个运行时的 ModuleConfig 默认 startFunctions 都是 ["_start"]，
// 实例化时会自动调用；ExecuteContext 之后又显式调用一次 _start 作为
// 「command 模块」兼容路径，导致 main() 被执行两遍。
// 两条路径现在都通过 WithStartFunctions() 关掉自动调用。
func Test_StartCalledOnce(t *testing.T) {
	var calls atomic.Int64
	old, existed := TemplateFunc["Counter"]
	TemplateFunc["Counter"] = func() int { return int(calls.Add(1)) }
	defer func() {
		if existed {
			TemplateFunc["Counter"] = old
			return
		}
		delete(TemplateFunc, "Counter")
	}()

	t.Run("wazero", func(t *testing.T) {
		calls.Store(0)
		var w Wazero
		if err := w.ParseText("start.wasm", string(startCountWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("Main", &out); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("_start ran %d times, want 1", got)
		}
	})

	t.Run("wazy", func(t *testing.T) {
		calls.Store(0)
		var w Wazy
		if err := w.ParseText("start.wasm", string(startCountWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("Main", &out); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("_start ran %d times, want 1", got)
		}
	})
}
