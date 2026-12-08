# testdata/bench —— 五个引擎的性能基准资产

这里放 [`bench_test.go`](../../bench_test.go) 用到的**同一份页面**，以及上次跑出来的
**原始基准数据**。基准报告见 [`docs/benchmark.md`](../../docs/benchmark.md)。

> `bench_test.go` 本身必须留在仓库根目录：Go 只编译包目录下的 `*_test.go`，
> 放到 `testdata/` 会被忽略（Go 显式跳过 `testdata`）。所以这里只放**页面/数据/结果**。

## 负载

同一份工作：把「标题 + 列表」渲染成 `T|0:1;1:2;...;`（`benchWant()` 生成期望值）。
`TestBenchWorkloadParity` 会检查五个引擎的输出逐字节相同——这是数字能横向比较的前提。

| 文件 | 给谁用 | 说明 |
|---|---|---|
| `page.tmpl` | `Template` | `{{.Title}}` 加 `{{range $i,$v := .Items}}{{$i}}:{{$v}};{{end}}` |
| `pure.tmpl` | `Template` | 点对象直接是 `[]int`：`{{range $i,$v := .}}{{$i}}:{{$v}};{{end}}` |
| `yaegi.go` | `Yaegi` / `Yaegi2` | `this.Get` 取一次字段 → `items.([]int)` 原生遍历 |
| `yaegi_pure.go` | `Yaegi` / `Yaegi2` | `dot.([]int)` 直接遍历 |
| `guest.go` | `Wazero` / `Wazy` | TinyGo guest，四个入口（见下） |
| `guest.wasm` | `Wazero` / `Wazy` | `guest.go` 编出来的 core module（wasip1，33 KiB） |

`guest.go` 的四个入口，对应 [`docs/wasm-performance.md`](../../docs/wasm-performance.md) 里
「点对象 → 页面」的四种取数策略：

| 入口 | 宿主调用 | 用途 |
|---|---|---|
| `Noop()` | 0 | 只实例化 + 空入口：量**固定开销** |
| `Render()` | 3×项数 | 逐项 `tf_root_get` + `tf_stringify`（旧写法） |
| `RenderJSON()` | 1～2 | 一次 `tf_root_json` 拿整段 JSON，guest 内解析 |
| `RenderI64()` | 1～2 | 一次 `tf_root_i64` 直接拿到 `[]int64`，零解析 |
| `RenderFlat(ptr,n)` | 0 | `[]int32` 扁平参数，guest 内直接遍历 |
| `Spin()` | — | 死循环，验证「ctx 取消能不能打断 guest」 |


宿主侧传参：

```go
// Template / Yaegi / Yaegi2：点对象或切片直接作为 in[0]
eng.Execute("", &out, &benchDot{Title: "T", Items: []int{1, 2, 3}})
eng.Execute("", &out, []int{1, 2, 3})

// WASM：点对象作为 root（RootAsFirstArg），纯执行走扁平参数
w := &Wazero{RootAsFirstArg: true}
w.Execute("Render", &out, dot)                  // guest: tf_root_handle() → Title / Items
w.Execute("RenderFlat", &out, nil, []int32{...}) // in[0]=nil：不装箱 root
```

## 重建 guest.wasm

```bash
set WASMOPT=I:\Goo\binaryen\bin\wasm-opt.exe    # TinyGo 的 wasm 目标需要 Binaryen
tinygo build -no-debug -o testdata/bench/guest.wasm \
    -target=wasip1 -buildmode=c-shared testdata/bench/guest.go
```

ABI 细节见 [`testdata/wwwroot/wazy/general.go`](../wwwroot/wazy/general.go) 与
[`docs/wasm.md`](../../docs/wasm.md)：入口返回的是指向 `(ptr,len)` 描述符的指针，
返回体必须落在**包级变量**里（局部切片会被 GC 回收）。

## 原始数据

`results/` 是生成 `docs/benchmark.md` 的输入（`go test -bench` 的原始输出）：

| 文件 | 内容 |
|---|---|
| `results/parse.txt` | `BenchmarkParse`：`-cpu 8 -benchtime 10x -count 3` |
| `results/exec.txt` | `BenchmarkExecute`：`-cpu 1,2,4,8 -benchtime 200ms -count 3` |
| `results/strategies.txt` | `BenchmarkWasmStrategy`（四种取数策略）：`-cpu 1,8 -benchtime 300ms -count 3` |
| `results/reuse.txt` | `BenchmarkWasmReuse`（实例池 off/on）：`-cpu 8 -benchtime 200ms -count 3` |

重新生成报告（不重跑基准）：

```bash
# 五个引擎的对比表 → docs/benchmark.md
go run ./internal/benchreport \
    -in testdata/bench/results/parse.txt \
    -in testdata/bench/results/exec.txt \
    -out docs/benchmark.md
```

`docs/wasm-performance.md` 里的策略表来自 `results/strategies.txt`（取每格的
最小 `ns/op`），是手写整理的快照；重跑后请同步更新数字。

`internal/benchreport` 对同名基准取 `ns/op` 最小值（`-count N` 取最好成绩），
所以多轮数据放在一起也不会互相污染。
