package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/samyfodil/wazy/api"
)

// bigMemWasm 声明 2 页内存（128KiB）的最小模块，用于验证内存上限护栏。
//
//	(module (memory 2))
var bigMemWasm = []byte{
	0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00, // magic + version
	// memory section：1 个内存，limits = {min: 2, 无 max}
	0x05, 0x03, 0x01, 0x00, 0x02,
}

// Test_MemoryLimitPages 校验两侧的内存页上限护栏。
func Test_MemoryLimitPages(t *testing.T) {
	t.Run("wazero", func(t *testing.T) {
		var ok Wazero // 默认：不限制
		if err := ok.ParseText("bigmem.wasm", string(bigMemWasm)); err != nil {
			t.Fatalf("unlimited parse: %v", err)
		}
		_ = ok.Close()

		var limited Wazero
		limited.MemoryLimitPages = 1 // 1 页 = 64KiB < 声明的 2 页
		err := limited.ParseText("bigmem.wasm", string(bigMemWasm))
		if err == nil {
			_ = limited.Close()
			t.Fatal("want error when memory exceeds limit")
		}
	})

	t.Run("wazy", func(t *testing.T) {
		var ok Wazy
		if err := ok.ParseText("bigmem.wasm", string(bigMemWasm)); err != nil {
			t.Fatalf("unlimited parse: %v", err)
		}
		_ = ok.Close()

		var limited Wazy
		limited.MemoryLimitPages = 1
		err := limited.ParseText("bigmem.wasm", string(bigMemWasm))
		if err == nil {
			_ = limited.Close()
			t.Fatal("want error when memory exceeds limit")
		}
	})
}

// Test_MemoryCapacityFromMax 覆盖「按 max 预分配」开关。
//
// 注意：该开关必须与 MemoryLimitPages 一起用——模块未声明 max 时，
// 预分配会按 4GiB 进行（实测直接 OOM），两侧 parse 都会拒绝这种组合。
func Test_MemoryCapacityFromMax(t *testing.T) {
	t.Run("requires-limit", func(t *testing.T) {
		var w Wazero
		w.MemoryCapacityFromMax = true
		if err := w.ParseText("envchain.wasm", string(envChainWasm)); err == nil {
			_ = w.Close()
			t.Fatal("wazero: want error when MemoryCapacityFromMax without MemoryLimitPages")
		}

		var z Wazy
		z.MemoryCapacityFromMax = true
		if err := z.ParseText("envchain.wasm", string(envChainWasm)); err == nil {
			_ = z.Close()
			t.Fatal("wazy: want error when MemoryCapacityFromMax without MemoryLimitPages")
		}
	})

	t.Run("wazero", func(t *testing.T) {
		var w Wazero
		w.MemoryCapacityFromMax = true
		w.MemoryLimitPages = 2 // 128KiB，足以跑 fixture
		if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()
		var out bytes.Buffer
		if err := w.Execute("Main", &out); err != nil {
			t.Fatalf("execute: %v", err)
		}
	})

	t.Run("wazy", func(t *testing.T) {
		var w Wazy
		w.MemoryCapacityFromMax = true
		w.MemoryLimitPages = 2
		if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()
		var out bytes.Buffer
		if err := w.Execute("Main", &out); err != nil {
			t.Fatalf("execute: %v", err)
		}
	})
}

// Test_wazy_CoreFeaturesV3 覆盖 wazy 独有特性：用 Wasm 3.0 特性集跑 V2 模块。
func Test_wazy_CoreFeaturesV3(t *testing.T) {
	var w Wazy
	w.CoreFeatures = api.CoreFeaturesV3
	if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
		t.Fatalf("parse with V3: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("Main", &out); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// Test_wazy_TableLimitElements 覆盖 wazy 独有的表元素上限开关（smoke）。
func Test_wazy_TableLimitElements(t *testing.T) {
	var w Wazy
	w.TableLimitElements = 1024
	if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("Main", &out); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// Test_wazy_ReadOnlyCache 覆盖只读编译缓存：先正常解析写入缓存，
// 再用只读模式解析同一模块（命中缓存即用，未命中退回内存编译）。
func Test_wazy_ReadOnlyCache(t *testing.T) {
	var warm Wazy
	warm.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := warm.ParseFile(wazyTestWasm); err != nil {
		t.Fatalf("warm parse: %v", err)
	}
	_ = warm.Close()

	var ro Wazy
	ro.ReadOnlyCache = true
	ro.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := ro.ParseFile(wazyTestWasm); err != nil {
		t.Fatalf("read-only cache parse: %v", err)
	}
	defer ro.Close()

	var out bytes.Buffer
	if err := ro.Execute("add", &out, uint32(1), uint32(2)); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// Test_wazy_CloseOnContextDone 校验「ctx 取消即关闭 Module」：
// guest 卡在 host 函数（TemplateFunc）里时取消 ctx，host 函数返回后
// guest 调用应立即失败，而不是继续执行后续 guest 代码。
func Test_wazy_CloseOnContextDone(t *testing.T) {
	// 与 envchain_test.go 的 fixture 配合：Main 会 tf_lookup("Echo") → tf_call。
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	old, existed := TemplateFunc["Echo"]
	TemplateFunc["Echo"] = func() string {
		once.Do(func() { close(entered) })
		<-release
		return "after-release"
	}
	defer func() {
		if existed {
			TemplateFunc["Echo"] = old
			return
		}
		delete(TemplateFunc, "Echo")
	}()

	run := func(t *testing.T, closeOnDone bool) error {
		var w Wazy
		w.CloseOnContextDone = closeOnDone
		if err := w.ParseText("envchain.wasm", string(envChainWasm)); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- w.ExecuteContext(ctx, "Main", &out) }()

		// 等 guest 真正进入 host 函数，再取消。
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("guest never reached the host function")
		}
		cancel()

		// context.AfterFunc 的回调是异步的：给它一点时间真正关闭 Module，
		// 然后再放开 host 函数，否则会与「guest 继续跑完」竞争。
		time.Sleep(300 * time.Millisecond)

		// 放开 host 函数：此时 ctx 已取消。
		close(release)

		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("ExecuteContext did not return after host function released")
			return nil
		}
	}

	t.Run("force-close", func(t *testing.T) {
		// release 只能关闭一次，这里单独跑一遍。
		release = make(chan struct{})
		once = sync.Once{}
		err := run(t, true)
		if err == nil {
			t.Fatal("want error when module is force-closed on ctx cancel")
		}
	})

	t.Run("native", func(t *testing.T) {
		release = make(chan struct{})
		once = sync.Once{}
		err := run(t, false)
		// wazy 原生语义：ctx 取消不关闭模块，host 函数返回后 guest 继续跑完，
		// 因此这里应当正常返回 nil（与 force-close 形成对照）。
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("native mode should complete (or stop with ctx error), got %v", err)
		}
	})
}
