package vweb_dynamic

// WASM 实例复用池（Wazero / Wazy）的行为测试：
//   - 复用真的发生了（池只新建一次，之后都从池里取）；
//   - 宿主侧状态不串味（root 不会从上一次请求漏到下一次）；
//   - 并发下每个请求拿到独立实例，输出都正确；
//   - Parse 换代 / Close 时，池里的实例都被销毁。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

const benchGuestRel = "bench/guest.wasm"

// reuseEngines 是两个支持实例复用的后端。
var reuseEngines = []string{"wazero", "wazy"}

// newReuseEngine 载入基准 guest，返回引擎与池的统计钩子。
func newReuseEngine(t *testing.T, engine string, reuse bool, maxIdle int) (pageEngine, func() (instancePoolStats, bool)) {
	t.Helper()
	root := benchRoot(t)
	path := filepath.Join(root, filepath.FromSlash(benchGuestRel))

	var eng pageEngine
	var stats func() (instancePoolStats, bool)

	switch engine {
	case "wazero":
		w := &Wazero{ReuseInstances: reuse, MaxIdleInstances: maxIdle, RootAsFirstArg: true}
		w.SetPath(root, benchGuestRel)
		if err := w.ParseFile(path); err != nil {
			t.Fatal(err)
		}
		eng = w
		stats = func() (instancePoolStats, bool) {
			w.mu.RLock()
			defer w.mu.RUnlock()
			if w.pool == nil {
				return instancePoolStats{}, false
			}
			return w.pool.stats(), true
		}
	case "wazy":
		w := &Wazy{ReuseInstances: reuse, MaxIdleInstances: maxIdle, RootAsFirstArg: true}
		w.SetPath(root, benchGuestRel)
		if err := w.ParseFile(path); err != nil {
			t.Fatal(err)
		}
		eng = w
		stats = func() (instancePoolStats, bool) {
			w.mu.RLock()
			defer w.mu.RUnlock()
			if w.pool == nil {
				return instancePoolStats{}, false
			}
			return w.pool.stats(), true
		}
	default:
		t.Fatalf("unknown engine %q", engine)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, stats
}

// Test_reuse_Instances 复用生效、输出正确、池计数符合预期。
func Test_reuse_Instances(t *testing.T) {
	for _, engine := range reuseEngines {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			eng, stats := newReuseEngine(t, engine, true, 4)

			for i := 0; i < 3; i++ {
				var out bytes.Buffer
				if err := eng.Execute("Render", &out, benchDotOf(4)); err != nil {
					t.Fatalf("execute #%d: %v", i, err)
				}
				if got, want := out.String(), benchWant(4, true); got != want {
					t.Fatalf("execute #%d: got %q, want %q", i, got, want)
				}
			}

			st, ok := stats()
			if !ok {
				t.Fatal("pool 未创建（ReuseInstances 没生效）")
			}
			if st.Created != 1 {
				t.Errorf("Created = %d, want 1（应该只实例化一次）", st.Created)
			}
			if st.Reused != 2 {
				t.Errorf("Reused = %d, want 2（后两次都应该复用）", st.Reused)
			}
		})
	}
}

// Test_reuse_RootIsolation 上一个请求的 root 不能漏到下一个请求。
func Test_reuse_RootIsolation(t *testing.T) {
	for _, engine := range reuseEngines {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			eng, _ := newReuseEngine(t, engine, true, 4)

			var out bytes.Buffer
			if err := eng.Execute("Render", &out, benchDotOf(2)); err != nil {
				t.Fatal(err)
			}
			if got, want := out.String(), benchWant(2, true); got != want {
				t.Fatalf("第一次: got %q, want %q", got, want)
			}

			// 第二次不带 root：guest 里 tf_root_handle() == 0，应该输出空串，
			// 而不是上一次的 Title/Items。
			out.Reset()
			if err := eng.Execute("Render", &out); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != "" {
				t.Fatalf("第二次（无 root）: got %q, want 空串（root 串味了）", got)
			}
		})
	}
}

// Test_reuse_Concurrent 并发下每个请求独占一个实例，输出都正确；
// 峰值过后池里要留下可复用的实例。
func Test_reuse_Concurrent(t *testing.T) {
	for _, engine := range reuseEngines {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			eng, stats := newReuseEngine(t, engine, true, 2)

			const n = 16
			var wg sync.WaitGroup
			errs := make(chan error, n)
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					var out bytes.Buffer
					if err := eng.Execute("Render", &out, benchDotOf(3)); err != nil {
						errs <- err
						return
					}
					if got, want := out.String(), benchWant(3, true); got != want {
						errs <- fmt.Errorf("goroutine %d: got %q, want %q", i, got, want)
					}
				}(i)
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}

			st, _ := stats()
			if st.Created < 1 {
				t.Errorf("Created = %d, want >= 1", st.Created)
			}

			var out bytes.Buffer
			if err := eng.Execute("Render", &out, benchDotOf(3)); err != nil {
				t.Fatal(err)
			}
			st2, _ := stats()
			if st2.Reused <= st.Reused {
				t.Errorf("并发结束后没有复用：Reused %d → %d（Idle=%d）", st.Reused, st2.Reused, st2.Idle)
			}
		})
	}
}

// Test_reuse_Disabled 默认不复用：池不存在，每次都是新实例。
func Test_reuse_Disabled(t *testing.T) {
	for _, engine := range reuseEngines {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			eng, stats := newReuseEngine(t, engine, false, 0)
			if _, ok := stats(); ok {
				t.Fatal("ReuseInstances=false 时不应该建池")
			}
			var out bytes.Buffer
			if err := eng.Execute("Render", &out, benchDotOf(2)); err != nil {
				t.Fatal(err)
			}
			if got, want := out.String(), benchWant(2, true); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

// Test_reuse_AfterReparse Parse 换代后旧池必须销毁，新池重新开始计数。
func Test_reuse_AfterReparse(t *testing.T) {
	root := benchRoot(t)
	path := filepath.Join(root, filepath.FromSlash(benchGuestRel))

	w := &Wazero{ReuseInstances: true, RootAsFirstArg: true}
	w.SetPath(root, benchGuestRel)
	if err := w.ParseFile(path); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("Render", &out, benchDotOf(2)); err != nil {
		t.Fatal(err)
	}
	w.mu.RLock()
	oldPool := w.pool
	w.mu.RUnlock()
	if oldPool == nil {
		t.Fatal("第一次 Parse 后应该有池")
	}

	// 再次 Parse：同一份 wasm，但 runtime/compiled module 换了一代
	if err := w.ParseFile(path); err != nil {
		t.Fatal(err)
	}
	w.mu.RLock()
	newPool := w.pool
	w.mu.RUnlock()
	if newPool == nil || newPool == oldPool {
		t.Fatal("换代后应该换成新池")
	}
	oldPool.mu.Lock()
	oldClosed := oldPool.closed
	oldPool.mu.Unlock()
	if !oldClosed {
		t.Fatal("旧池没有被关闭")
	}
	if st := newPool.stats(); st.Created != 0 {
		t.Errorf("新池 Created = %d, want 0", st.Created)
	}

	out.Reset()
	if err := w.Execute("Render", &out, benchDotOf(2)); err != nil {
		t.Fatalf("换代后执行: %v", err)
	}
	if got, want := out.String(), benchWant(2, true); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Test_reuse_CloseIsIdempotent Close 后池被销毁，再 Execute 返回未解析错误。
func Test_reuse_CloseIsIdempotent(t *testing.T) {
	for _, engine := range reuseEngines {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			eng, stats := newReuseEngine(t, engine, true, 4)
			if _, ok := stats(); !ok {
				t.Fatal("池未创建")
			}
			var out bytes.Buffer
			if err := eng.Execute("Render", &out, benchDotOf(2)); err != nil {
				t.Fatal(err)
			}

			if err := eng.Close(); err != nil {
				t.Fatal(err)
			}
			if err := eng.Close(); err != nil {
				t.Fatal(err) // 幂等
			}
			if _, ok := stats(); ok {
				t.Fatal("Close 之后池应该被清空")
			}
			out.Reset()
			if err := eng.Execute("Render", &out, benchDotOf(2)); !errors.Is(err, errTemplateNotParse) {
				t.Fatalf("Close 之后: %v, want %v", err, errTemplateNotParse)
			}
		})
	}
}

// Test_reuse_NoHandleLeak 复用实例时，宿主侧句柄表不能随请求数增长
// （每次 releaseModule 都要把该 module 的句柄从全局表里删掉）。
func Test_reuse_NoHandleLeak(t *testing.T) {
	for _, engine := range reuseEngines {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			eng, _ := newReuseEngine(t, engine, true, 2)

			countHandles := func() int {
				switch e := eng.(type) {
				case *Wazero:
					e.envTable.mu.RLock()
					defer e.envTable.mu.RUnlock()
					return len(e.envTable.objects)
				case *Wazy:
					e.envTable.mu.RLock()
					defer e.envTable.mu.RUnlock()
					return len(e.envTable.objects)
				}
				return -1
			}

			for i := 0; i < 60; i++ {
				var out bytes.Buffer
				if err := eng.Execute("Render", &out, benchDotOf(4)); err != nil {
					t.Fatalf("execute #%d: %v", i, err)
				}
			}
			if n := countHandles(); n != 0 {
				t.Fatalf("句柄表残留 %d 个对象，应该为 0（句柄泄漏）", n)
			}
		})
	}
}

// Test_reuse_CancelDropsInstance 入口就被拒的请求不碰池；正常请求从 0 开始创建实例。
func Test_reuse_CancelDropsInstance(t *testing.T) {
	root := benchRoot(t)
	path := filepath.Join(root, filepath.FromSlash(benchGuestRel))

	w := &Wazero{ReuseInstances: true, RootAsFirstArg: true, CloseOnContextDone: true}
	w.SetPath(root, benchGuestRel)
	if err := w.ParseFile(path); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := w.ExecuteContext(ctx, "Render", &out, benchDotOf(2)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	if err := w.Execute("Render", &out, benchDotOf(2)); err != nil {
		t.Fatal(err)
	}
	w.mu.RLock()
	st := w.pool.stats()
	w.mu.RUnlock()
	if st.Created != 1 {
		t.Errorf("Created = %d, want 1", st.Created)
	}
}
