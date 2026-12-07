package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"os"
	"sync"
	"testing"
)

const wazyTestWasm = "testdata/wwwroot/wazero/add.wasm"

// guest 侧示例（TinyGo，env 桥 / root 对象 / 扁平参数）见 testdata/wwwroot/wazy/general.go。

// Test_wazy 与 Test_wazero 对齐：同一份 core WASM 在 wazy 下也能解析并执行入口。
func Test_wazy(t *testing.T) {
	var wz Wazy
	wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := wz.ParseFile(wazyTestWasm); err != nil {
		t.Fatal(err)
	}
	defer wz.Close()

	var out bytes.Buffer
	if err := wz.Execute("add", &out, uint32(1), uint32(2)); err != nil {
		t.Fatal(err)
	}
	t.Logf("body=%q", out.String())
}

// Test_wazy_stdout 覆盖 Execute 写 os.Stdout 的旧路径（与 Test_wazero 行为一致）。
func Test_wazy_stdout(t *testing.T) {
	var wz Wazy
	wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := wz.ParseFile(wazyTestWasm); err != nil {
		t.Fatal(err)
	}
	defer wz.Close()

	if err := wz.Execute("add", os.Stdout, uint32(1), uint32(2)); err != nil {
		t.Fatal(err)
	}
}

func Test_wazy_NotParsed(t *testing.T) {
	var wz Wazy
	var out bytes.Buffer
	err := wz.Execute("Main", &out)
	if !errors.Is(err, errTemplateNotParse) {
		t.Fatalf("want errTemplateNotParse, got %v", err)
	}
}

func Test_wazy_NilWriter(t *testing.T) {
	var wz Wazy
	if err := wz.Execute("Main", nil); err == nil {
		t.Fatal("want error for nil writer")
	}
}

func Test_wazy_EmptyWasm(t *testing.T) {
	var wz Wazy
	if err := wz.ParseText("empty.wasm", ""); err == nil {
		t.Fatal("want error for empty wasm")
	}
	if err := wz.Parse(nil); err == nil {
		t.Fatal("want error for nil reader")
	}
	if err := wz.ParseFile(""); err == nil {
		t.Fatal("want error for empty path")
	}
}

// Test_wazy_ReParse 覆盖可重入：连续解析两次不应泄漏或报错。
func Test_wazy_ReParse(t *testing.T) {
	var wz Wazy
	wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	for i := 0; i < 2; i++ {
		if err := wz.ParseFile(wazyTestWasm); err != nil {
			t.Fatalf("parse #%d: %v", i, err)
		}
		var out bytes.Buffer
		if err := wz.Execute("add", &out, uint32(1), uint32(2)); err != nil {
			t.Fatalf("execute #%d: %v", i, err)
		}
	}
	if err := wz.Close(); err != nil {
		t.Fatal(err)
	}
	// 幂等
	if err := wz.Close(); err != nil {
		t.Fatal(err)
	}
}

// Test_wazy_ContextCanceled 覆盖请求级 ctx 取消：wazy 始终可被打断，
// 且取消后返回的错误应能 errors.Is 到 context.Canceled。
func Test_wazy_ContextCanceled(t *testing.T) {
	var wz Wazy
	wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := wz.ParseFile(wazyTestWasm); err != nil {
		t.Fatal(err)
	}
	defer wz.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := wz.ExecuteContext(ctx, "add", &out, uint32(1), uint32(2))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// Test_wazy_Concurrent 覆盖并发 Execute：每个调用各自实例化独立 Module。
func Test_wazy_Concurrent(t *testing.T) {
	var wz Wazy
	wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := wz.ParseFile(wazyTestWasm); err != nil {
		t.Fatal(err)
	}
	defer wz.Close()

	const n = 8
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var out bytes.Buffer
			if err := wz.Execute("add", &out, uint32(i), uint32(i)); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// Test_wazy_Interpreter 覆盖解释器引擎（wazy 特有开关）。
func Test_wazy_Interpreter(t *testing.T) {
	var wz Wazy
	wz.Interpreter = true
	wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := wz.ParseFile(wazyTestWasm); err != nil {
		t.Fatal(err)
	}
	defer wz.Close()

	var out bytes.Buffer
	if err := wz.Execute("add", &out, uint32(2), uint32(3)); err != nil {
		t.Fatal(err)
	}
}

// Test_wazy_SetPathConcurrent 覆盖 SetPath 与 Execute 并发（读侧使用快照）。
func Test_wazy_SetPathConcurrent(t *testing.T) {
	var wz Wazy
	if err := wz.ParseFile(wazyTestWasm); err != nil {
		t.Fatal(err)
	}
	defer wz.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			wz.SetPath("testdata/wwwroot/", "wazero/add.wasm")
		}
	}()
	go func() {
		defer wg.Done()
		var out bytes.Buffer
		for i := 0; i < 20; i++ {
			if err := wz.Execute("add", &out, uint32(1), uint32(2)); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	wg.Wait()
}
