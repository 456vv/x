package vweb_dynamic

// WASM 的请求取消语义测试。
//
// 结论（也是这三个用例守住的契约）：
//   - Wazero 只有打开 CloseOnContextDone 时才能打断正在跑的 guest（含死循环）；
//     关掉它（默认）时 ctx 只在进入 ExecuteContext 时检查一次——换来的是
//     每次 guest 调用少约 1ms 的监听开销。
//   - Wazy 的引擎本身可中断，不需要开关。

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// wasmSpin 是死循环入口（见 testdata/bench/guest.go 的 Spin）。
const wasmSpin = "Spin"

// spinCancelled 跑一个死循环 guest，50ms 后取消 ctx，
// 要求在 3s 内返回且错误 errors.Is 到 context.Canceled。
func spinCancelled(t *testing.T, eng pageEngine) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)

	done := make(chan error, 1)
	go func() {
		var out bytes.Buffer
		done <- eng.ExecuteContext(ctx, wasmSpin, &out)
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want cancellation error, got nil")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("errors.Is(err, context.Canceled) = false, err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("guest 死循环没有被 ctx 打断（3s 未返回）")
	}
}

// Test_wazero_ContextCancelSpin 覆盖 Wazero 打开硬中断开关后的行为。
func Test_wazero_ContextCancelSpin(t *testing.T) {
	root := benchRoot(t)
	const rel = "bench/guest.wasm"

	w := &Wazero{CloseOnContextDone: true}
	w.SetPath(root, rel)
	if err := w.ParseFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	spinCancelled(t, w)
}

// Test_wazero_ContextCancelBeforeCall 覆盖默认路径（不开硬中断）：
// 进入时 ctx 已经取消 → 直接返回 ctx.Err()，不会启动 guest。
func Test_wazero_ContextCancelBeforeCall(t *testing.T) {
	root := benchRoot(t)
	const rel = "bench/guest.wasm"

	var w Wazero
	w.SetPath(root, rel)
	if err := w.ParseFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := w.ExecuteContext(ctx, wasmSpin, &out)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errors.Is(err, context.Canceled) = false, err = %v", err)
	}
}

// Test_wazy_ContextCancelSpin 覆盖 Wazy：引擎本身可中断，不需要任何开关。
func Test_wazy_ContextCancelSpin(t *testing.T) {
	root := benchRoot(t)
	const rel = "bench/guest.wasm"

	var w Wazy
	w.SetPath(root, rel)
	if err := w.ParseFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	spinCancelled(t, &w)
}
