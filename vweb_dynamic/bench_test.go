package vweb_dynamic

// 五个引擎（template / yaegi / yaegi2 / wazero / wazy）的横向性能基准。
//
// 页面、guest 源码、以及上次跑出来的原始数据都在 testdata/bench/：
//
//	testdata/bench/readme.md        负载说明、guest 重建命令、结果文件说明
//	testdata/bench/page.tmpl        点对象（Title + Items）渲染页面
//	testdata/bench/pure.tmpl        纯执行页面（点对象就是 []int）
//	testdata/bench/yaegi.go         yaegi(v1)/yaegi2 共用的 Go 页面
//	testdata/bench/yaegi_pure.go    纯执行 Go 页面
//	testdata/bench/guest.go         TinyGo guest 源码（core module）
//	testdata/bench/guest.wasm       上面编出来的产物
//	testdata/bench/results/*.txt    上一次基准的原始输出（docs/benchmark.md 的输入）
//
// 设计目标：**同一份工作，逐字节相同的输出**，因此数字可以直接横向比较。
//   - pageN   结构体点对象（Title + N 项列表）渲染：走各引擎「点对象 → 页面」的桥
//   - pureN   纯执行：点对象直接是 []int（WASM 走扁平参数），没有逐项桥接开销
//
// 运行（结果表格由 internal/benchreport 生成，见 docs/benchmark.md）：
//
//	go test -run '^$' -bench BenchmarkParse -benchmem -cpu 8 -benchtime 10x -count 3 -timeout 0 ./ > testdata/bench/results/parse.txt
//	go test -run '^$' -bench BenchmarkExecute -benchmem -cpu 1,2,4,8 -benchtime 200ms -count 3 -timeout 0 ./ > testdata/bench/results/exec.txt
//	go run ./internal/benchreport -in testdata/bench/results/parse.txt -in testdata/bench/results/exec.txt -out docs/benchmark.md

import (
	"bytes"
	"context"
	"flag"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

// benchEngineNames 是参与对比的五个引擎（ixgo 不在本次范围）。
var benchEngineNames = []string{"template", "yaegi", "yaegi2", "wazero", "wazy"}

// pageEngine 是五个引擎共同的方法集：切换引擎只改类型名。
type pageEngine interface {
	SetPath(root, page string)
	Parse(r io.Reader) error
	ParseText(name, content string) error
	ParseFile(path string) error
	Execute(name string, out io.Writer, in ...any) error
	ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
	Close() error
}

// benchDot 是渲染基准的点对象；字段名必须与 guest.go 里的 tf_root_* 路径一致。
type benchDot struct {
	Title string
	Items []int
}

// benchDotOf 构造 Title + N 项（1..N）的点对象。
func benchDotOf(n int) *benchDot {
	items := make([]int, n)
	for i := range items {
		items[i] = i + 1
	}
	return &benchDot{Title: "T", Items: items}
}

// benchItems 返回纯执行基准的入参 1..n。
func benchItems(n int) []int {
	items := make([]int, n)
	for i := range items {
		items[i] = i + 1
	}
	return items
}

// benchItems32 与 benchItems 相同，但用 int32：WASM 的扁平参数是 i32。
func benchItems32(n int) []int32 {
	items := make([]int32, n)
	for i := range items {
		items[i] = int32(i + 1)
	}
	return items
}

// benchWant 是基准页面的期望输出（withTitle=false 时只输出列表部分）。
func benchWant(n int, withTitle bool) string {
	var sb bytes.Buffer
	if withTitle {
		sb.WriteString("T|")
	}
	for i := 1; i <= n; i++ {
		sb.WriteString(strconv.Itoa(i - 1))
		sb.WriteByte(':')
		sb.WriteString(strconv.Itoa(i))
		sb.WriteByte(';')
	}
	return sb.String()
}

// newBenchEngine 返回一个未载入页面的引擎实例。
func newBenchEngine(engine string) pageEngine {
	switch engine {
	case "template":
		return &Template{}
	case "yaegi":
		return &Yaegi{}
	case "yaegi2":
		return &Yaegi2{}
	case "wazero":
		// 点对象作为 root 交给 guest（tf_root_handle）
		return &Wazero{RootAsFirstArg: true}
	case "wazy":
		return &Wazy{RootAsFirstArg: true}
	}
	panic("unknown engine: " + engine)
}

// benchPages 返回该引擎的（点对象页面, 纯执行页面）路径（相对 root）。
func benchPages(engine string) (page, pure string) {
	switch engine {
	case "template":
		return "bench/page.tmpl", "bench/pure.tmpl"
	case "yaegi", "yaegi2":
		return "bench/yaegi.go", "bench/yaegi_pure.go"
	case "wazero", "wazy":
		// 同一份 core WASM，两个入口：Render（root）/ RenderFlat（扁平参数）
		return "bench/guest.wasm", "bench/guest.wasm"
	}
	panic("unknown engine: " + engine)
}

// benchCopyDir 把基准页面复制到临时 GOPATH（yaegi2 会往 root 下写生成物）。
func benchCopyDir(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o777)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o666)
	})
}

var (
	benchRootOnce sync.Once
	benchRootPath string
	benchRootErr  error
	benchRigs     sync.Map // engine -> *benchRig
)

// benchRoot 返回进程级临时 GOPATH（首次调用时创建并复制基准页面）。
// 用进程级而不是 tb.TempDir()：-cpu / -count 会把同一个基准函数跑很多遍，
// 每遍都重新解析页面既慢，又让测量带上上一轮的 GC 噪声。
func benchRoot(tb testing.TB) string {
	tb.Helper()
	benchRootOnce.Do(func() {
		dir, err := os.MkdirTemp("", "vweb_dynamic_bench")
		if err != nil {
			benchRootErr = err
			return
		}
		benchRootPath = dir
		// testdata/bench 是基准页面与 guest 源码的落盘位置（build 标签无关，
		// 复制到临时 GOPATH 是因为 yaegi2 会往 root 下写生成物）。
		benchRootErr = benchCopyDir(filepath.Join("testdata", "bench"), filepath.Join(dir, "bench"))
	})
	if benchRootErr != nil {
		tb.Fatalf("prepare bench root: %v", benchRootErr)
	}
	return benchRootPath
}

// benchRigCached 返回某个引擎的基准 rig：进程内只载入一次，跨 -cpu/-count 复用。
// 返回的实例不关闭（进程结束时由 OS 回收），这样计时里没有解析开销。
// 设 BENCH_NO_CACHE=1 可退回「每轮重新载入」，用于排查缓存对结果的影响
// （实测两者差异在噪声范围内）。
func benchRigCached(tb testing.TB, engine string) *benchRig {
	tb.Helper()
	if os.Getenv("BENCH_NO_CACHE") != "" {
		return newBenchRig(tb, engine, 8, 256)
	}
	if v, ok := benchRigs.Load(engine); ok {
		return v.(*benchRig)
	}
	rig := newBenchRig(tb, engine, 8, 256)
	actual, _ := benchRigs.LoadOrStore(engine, rig)
	if actual.(*benchRig) != rig {
		rig.close() // 另一个调用先存了，关掉自己这份
	}
	return actual.(*benchRig)
}

// benchRig 是一套已载入基准页面的引擎实例；execs 的键是 workload 名。
type benchRig struct {
	execs map[string]func(io.Writer) error
	close func()
}

// benchQuiet 在本次测试/基准期间关掉标准 logger：yaegi2 每次 Parse 都会打印一条
// 「AOT 副本缺失」的提示，既污染输出又引入 I/O 噪声。
// 只跑基准时由 TestMain 一次性关掉整个进程；这里给单元测试（如
// TestBenchWorkloadParity）单独用。
func benchQuiet(tb testing.TB) {
	tb.Helper()
	old := log.Writer()
	log.SetOutput(io.Discard)
	tb.Cleanup(func() { log.SetOutput(old) })
}

// TestMain 负责两件事：
//   - 基准期间把标准 logger 关掉（yaegi2 的 AOT 提示会刷屏）；
//   - 进程结束时删掉基准用的临时 GOPATH。
func TestMain(m *testing.M) {
	if f := flag.Lookup("test.bench"); f != nil && f.Value.String() != "" {
		log.SetOutput(io.Discard)
	}
	code := m.Run()
	if benchRootPath != "" {
		os.RemoveAll(benchRootPath)
	}
	os.Exit(code)
}

// newBenchRig 载入某个引擎的基准页面。small/large 决定两个 page 工作负载的规模。
func newBenchRig(tb testing.TB, engine string, small, large int) *benchRig {
	tb.Helper()
	benchQuiet(tb)

	root := benchRoot(tb)
	pageRel, pureRel := benchPages(engine)

	load := func(e pageEngine, rel string) {
		e.SetPath(root, rel)
		if err := e.ParseFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			tb.Fatalf("%s: parse %s: %v", engine, rel, err)
		}
	}
	nameSmall := "page" + strconv.Itoa(small)
	nameLarge := "page" + strconv.Itoa(large)
	namePure := "pure" + strconv.Itoa(large)

	switch engine {
	case "template", "yaegi", "yaegi2":
		dotSmall, dotLarge := benchDotOf(small), benchDotOf(large)
		items := benchItems(large)

		page := newBenchEngine(engine)
		load(page, pageRel)
		pure := newBenchEngine(engine)
		load(pure, pureRel)

		return &benchRig{
			execs: map[string]func(io.Writer) error{
				nameSmall: func(w io.Writer) error { return page.Execute("", w, dotSmall) },
				nameLarge: func(w io.Writer) error { return page.Execute("", w, dotLarge) },
				namePure:  func(w io.Writer) error { return pure.Execute("", w, items) },
			},
			close: func() {
				_ = page.Close()
				_ = pure.Close()
			},
		}
	}

	// WASM：点对象 → root（RootAsFirstArg），纯执行 → 扁平 []int32。
	dotSmall, dotLarge := benchDotOf(small), benchDotOf(large)
	items32 := benchItems32(large)

	w := newBenchEngine(engine)
	load(w, pageRel)

	return &benchRig{
		execs: map[string]func(io.Writer) error{
			nameSmall: func(out io.Writer) error { return w.Execute("Render", out, dotSmall) },
			nameLarge: func(out io.Writer) error { return w.Execute("Render", out, dotLarge) },
			namePure: func(out io.Writer) error {
				// in[0]=nil：不装箱 root；in[1:] 作为扁平参数传给 RenderFlat
				return w.Execute("RenderFlat", out, nil, items32)
			},
		},
		close: func() { _ = w.Close() },
	}
}

// TestBenchWorkloadParity 是基准可信度的前提：五个引擎在同一份页面上必须
// 产出逐字节相同的渲染结果。
func TestBenchWorkloadParity(t *testing.T) {
	const small, large = 3, 4

	for _, engine := range benchEngineNames {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			rig := newBenchRig(t, engine, small, large)
			defer rig.close()

			want := map[string]string{
				"page3": benchWant(small, true),
				"page4": benchWant(large, true),
				"pure4": benchWant(large, false),
			}
			for name, w := range want {
				exec, ok := rig.execs[name]
				if !ok {
					t.Fatalf("workload %q missing", name)
				}
				var buf bytes.Buffer
				if err := exec(&buf); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := buf.String(); got != w {
					t.Errorf("%s: got %q, want %q", name, got, w)
				}
			}
		})
	}
}

// benchWasmStrategies 是 WASM 的几种「点对象 → 页面」取数策略，见 guest.go。
var benchWasmStrategies = []string{"noop", "tf_item", "tf_json", "tf_i64", "flat"}

// newWasmStrategyRig 载入 guest，给出四种取数策略的 exec（都是 n 项数据）。
// 同一份 wasm、同一个引擎实例 → 实例化成本完全相同，差异只来自取数方式。
func newWasmStrategyRig(tb testing.TB, engine string, n int) *benchRig {
	return newWasmRig(tb, engine, n, false)
}

// newWasmRig 同 newWasmStrategyRig，但可以打开实例复用池。
func newWasmRig(tb testing.TB, engine string, n int, reuse bool) *benchRig {
	tb.Helper()
	benchQuiet(tb)

	root := benchRoot(tb)
	pageRel, _ := benchPages(engine)
	var w pageEngine
	switch engine {
	case "wazero":
		w = &Wazero{RootAsFirstArg: true, ReuseInstances: reuse}
	case "wazy":
		w = &Wazy{RootAsFirstArg: true, ReuseInstances: reuse}
	default:
		tb.Fatalf("unknown engine %q", engine)
	}
	w.SetPath(root, pageRel)
	if err := w.ParseFile(filepath.Join(root, filepath.FromSlash(pageRel))); err != nil {
		tb.Fatalf("%s: parse %s: %v", engine, pageRel, err)
	}

	dot := benchDotOf(n)
	items32 := benchItems32(n)

	return &benchRig{
		execs: map[string]func(io.Writer) error{
			// 只实例化 + 空入口：固定开销（InstantiateModule + _initialize）
			"noop": func(out io.Writer) error { return w.Execute("Noop", out) },
			// 逐项 tf_*：tf_root_get + tf_stringify×2
			"tf_item": func(out io.Writer) error { return w.Execute("Render", out, dot) },
			// 批量：Items 一次 tf_root_json + guest 内解析
			"tf_json": func(out io.Writer) error { return w.Execute("RenderJSON", out, dot) },
			// 批量零解析：Items 一次 tf_root_i64，直接拿到 []int64
			"tf_i64": func(out io.Writer) error { return w.Execute("RenderI64", out, dot) },
			// 扁平参数：0 次宿主调用
			"flat": func(out io.Writer) error { return w.Execute("RenderFlat", out, nil, items32) },
		},
		close: func() { _ = w.Close() },
	}
}

// TestWasmStrategyParity 保证四种取数策略的渲染结果一致（Noop 除外）。
func TestWasmStrategyParity(t *testing.T) {
	const n = 4
	for _, engine := range []string{"wazero", "wazy"} {
		engine := engine
		t.Run(engine, func(t *testing.T) {
			rig := newWasmStrategyRig(t, engine, n)
			defer rig.close()

			wantPage := benchWant(n, true)
			for _, s := range []string{"tf_item", "tf_json", "tf_i64"} {
				var buf bytes.Buffer
				if err := rig.execs[s](&buf); err != nil {
					t.Fatalf("%s: %v", s, err)
				}
				if got := buf.String(); got != wantPage {
					t.Errorf("%s: got %q, want %q", s, got, wantPage)
				}
			}
			var buf bytes.Buffer
			if err := rig.execs["flat"](&buf); err != nil {
				t.Fatal(err)
			}
			if got, want := buf.String(), benchWant(n, false); got != want {
				t.Errorf("flat: got %q, want %q", got, want)
			}
		})
	}
}

// BenchmarkWasmStrategy 把 WASM 的成本拆成「固定开销 + 每项开销」：
//
//	noop     只实例化 + 空入口          → 固定开销
//	tf_item  逐项 tf_*（默认写法）      → 固定 + 每项×N
//	tf_json  一次 tf_stringify_json     → 固定 + 解析×N
//	flat     扁平参数，0 次宿主调用     → 固定 + 纯 guest 计算
func BenchmarkWasmStrategy(b *testing.B) {
	const n = 256

	for _, engine := range []string{"wazero", "wazy"} {
		engine := engine
		b.Run(engine, func(b *testing.B) {
			rig := newWasmStrategyRig(b, engine, n)
			defer rig.close()

			for _, s := range benchWasmStrategies {
				exec, ok := rig.execs[s]
				if !ok {
					b.Fatalf("strategy %q missing", s)
				}

				b.Run(s+"/serial", func(b *testing.B) {
					var buf bytes.Buffer
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						buf.Reset()
						if err := exec(&buf); err != nil {
							b.Fatal(err)
						}
					}
				})

				b.Run(s+"/parallel", func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					b.RunParallel(func(pb *testing.PB) {
						var buf bytes.Buffer
						for pb.Next() {
							buf.Reset()
							if err := exec(&buf); err != nil {
								b.Errorf("%s/%s: %v", engine, s, err)
								return
							}
						}
					})
				})
			}
		})
	}
}

// BenchmarkWasmReuse 对比「每次新建实例」与「实例复用池」：
// 固定开销（noop）、小页面（8 项）、大页面（256 项）各跑一遍。
func BenchmarkWasmReuse(b *testing.B) {
	for _, engine := range []string{"wazero", "wazy"} {
		for _, reuse := range []bool{false, true} {
			name := "reuse=off"
			if reuse {
				name = "reuse=on"
			}
			engine, reuse := engine, reuse
			b.Run(engine+"/"+name, func(b *testing.B) {
				small := newWasmRig(b, engine, 8, reuse)
				defer small.close()
				large := newWasmRig(b, engine, 256, reuse)
				defer large.close()

				cases := []struct {
					name string
					exec func(io.Writer) error
				}{
					{"noop", small.execs["noop"]},
					{"page8", small.execs["tf_item"]},
					{"page256", large.execs["tf_item"]},
				}
				for _, c := range cases {
					exec := c.exec
					b.Run(c.name, func(b *testing.B) {
						var buf bytes.Buffer
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							buf.Reset()
							if err := exec(&buf); err != nil {
								b.Fatal(err)
							}
						}
					})
				}
			})
		}
	}
}

// BenchmarkParse 测「页面载入」成本：构造引擎 + ParseFile + Close。
// 每轮都重新构造实例，等价于热重载；编译缓存与 yaegi2 的生成物在预热时已经建好。
func BenchmarkParse(b *testing.B) {
	for _, engine := range benchEngineNames {
		engine := engine
		b.Run(engine, func(b *testing.B) {
			root := benchRoot(b)
			benchQuiet(b)
			pageRel, _ := benchPages(engine)
			path := filepath.Join(root, filepath.FromSlash(pageRel))

			// 预热：wazero/wazy 写编译缓存，yaegi2 生成 this 包与页面包
			warm := newBenchEngine(engine)
			warm.SetPath(root, pageRel)
			if err := warm.ParseFile(path); err != nil {
				b.Fatalf("warm parse: %v", err)
			}
			_ = warm.Close()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				eng := newBenchEngine(engine)
				eng.SetPath(root, pageRel)
				if err := eng.ParseFile(path); err != nil {
					b.Fatalf("parse: %v", err)
				}
				if err := eng.Close(); err != nil {
					b.Fatalf("close: %v", err)
				}
			}
		})
	}
}

// BenchmarkExecute 测「页面执行」成本：串行（解释执行）与并行（RunParallel）。
// -cpu 1,2,4,8 用来观察并行加速比。
func BenchmarkExecute(b *testing.B) {
	workloads := []string{"page8", "page256", "pure256"}

	for _, engine := range benchEngineNames {
		engine := engine
		b.Run(engine, func(b *testing.B) {
			rig := benchRigCached(b, engine)

			for _, wl := range workloads {
				exec, ok := rig.execs[wl]
				if !ok {
					b.Fatalf("workload %q missing", wl)
				}

				b.Run(wl+"/serial", func(b *testing.B) {
					var buf bytes.Buffer
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						buf.Reset()
						if err := exec(&buf); err != nil {
							b.Fatal(err)
						}
					}
				})

				b.Run(wl+"/parallel", func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					b.RunParallel(func(pb *testing.PB) {
						var buf bytes.Buffer
						for pb.Next() {
							buf.Reset()
							if err := exec(&buf); err != nil {
								b.Errorf("%s/%s: %v", engine, wl, err)
								return
							}
						}
					})
				})
			}
		})
	}
}
