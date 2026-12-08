# WASM 页面性能：钱花在哪、怎么省

> 同一份 guest（`testdata/bench/guest.go`，四个入口对应四种取数策略）、同一台机器
> （i7-4700MQ / 4 核 8 线程 / Windows），数据来自 `go test -bench`，原始输出在
> [`testdata/bench/results/strategies.txt`](../testdata/bench/results/strategies.txt)，命令见文末。
>
> 一句话：**WASM 慢不是因为 VM 慢，而是因为「每次请求都要新建一个实例」+「逐项过宿主桥」。**
> 下面三个改动把 256 项页面从 3.4 ms 压到 0.88 ms，8 线程吞吐提高 10 倍以上。

## TL;DR

| # | 改动 | 实测收益 | 改哪里 |
|---|---|---|---|
| ① | **批量取数**：桥上的 `tf_root_json` / `tf_root_i64`，一次拿整段，替掉每项 3 次 `tf_*` | 每项 5.8 µs → **1.6 µs**（json）/ **0.7 µs**（i64）；8 线程 3.01 ms → **0.47 ms** | 桥（已内置）+ guest 一行 |
| ② | **扁平参数**：宿主把数据当 `[]int32`/`string` 传进去，0 次宿主调用 | 每项 1.5 µs；整页 2.11 ms → 0.88 ms | 宿主 1 行 + guest 5 行 |
| ③ | **Wazero 关掉 per-call ctx 监听**（本仓库已默认） | 固定开销 1.46 ms → 0.50 ms | 库：1 个字段 + 1 行 |
| ④ | **实例复用池** `ReuseInstances`（本仓库已实现） | `noop` 427 µs → **115 µs**；`page8` 517 µs → **188 µs**；内存 511 KiB → **12 KiB**/次 | 1 个字段 |

## 1. 成本拆解

一次 `Execute` = **固定开销**（实例化 + `_initialize` + witgo host）+ **每项开销**（取数）+ 收尾。

给 guest 加了个 `Noop()`（只实例化 + 调一次空入口），就能把固定开销单独量出来。

### 1.1 五种取数策略（数据量 256 项）

| 策略 | 宿主调用次数 | Wazero 串行 | Wazy 串行 | 每项成本<br>(Wazero / Wazy) |
|---|---|---|---|---|
| `noop`（只实例化） | 0 | 501 µs | 165 µs | — |
| `tf_item`：逐项 `tf_root_get` + `tf_stringify`×2 | **768** | 1.99 ms | 1.12 ms | 5.82 µs / 3.71 µs |
| `tf_json`：一次 `tf_root_json` + guest 解析 | **1～2** | 1.07 ms | 0.59 ms | 2.23 µs / 1.65 µs |
| `tf_i64`：一次 `tf_root_i64`，零解析 | **1～2** | 0.92 ms | 0.35 ms | 1.64 µs / 0.72 µs |
| `flat`：`[]int32` 扁平参数 | **0** | 0.97 ms | 0.39 ms | 1.84 µs / 0.87 µs |

> 每项成本 = (该策略 − noop) / 256。`tf_i64` 和 `flat` 持平——两者都是「一次调用拿到
> guest 内存里的数组」，区别只是数据从 root 取还是从入口参数取。
> `tf_json` 多出来的那 ~0.6 µs/项 就是 guest 里的 JSON 解析。
> 数字有 ±20% 抖动（老机器 + GC），看量级和倍数即可。

### 1.2 并行：逐项桥会被一把锁卡死

| 策略 | Wazero 8 线程 | Wazy 8 线程 | 加速比（相对串行） |
|---|---|---|---|
| `noop` | 348 µs | 34 µs | 1.4× / 4.8× |
| `tf_item` | **3.01 ms** | **2.73 ms** | **0.66× / 0.41×（越并行越慢）** |
| `tf_json` | 490 µs | 81 µs | 2.2× / 7.3× |
| `tf_i64` | 473 µs | 113 µs | 1.9× / 3.1× |
| `flat` | 432 µs | 93 µs | 2.3× / 4.2× |

原因在 `envbridge.go`：`tf_root_get`/`tf_stringify` 每次都要拿 **引擎级共享**的
`envHandleTable.mu`（`sync.RWMutex`）。8 个 goroutine × 768 次加锁 → 全在排队。
批量接口只加 1 次锁，`flat` 一次都不加，所以并行才恢复正常。

### 1.3 固定开销：实例化不是唯一大头

在「已经实例化好的模块」上重复调用（诊断数据，见 §5）：

| 后端 | 裸 `Call`（空入口，复用实例） | 一次完整 `Execute`（含实例化） | 实例化 + `_initialize` |
|---|---|---|---|
| Wazero | 97 µs | 500 µs | ≈ 400 µs |
| Wazy | 57 µs | 139 µs | ≈ 80 µs |

也就是说：**复用实例后，每次调用本身的底价是 97 µs（Wazero）/ 57 µs（Wazy）**，
剩下的都是「每个请求新建一个模块实例」的钱（含 512 KiB 线性内存 + TinyGo 运行时初始化）。

### 1.4 元凶：`WithCloseOnContextDone(true)`

同一份 wasm、同一个实例，只改一个运行时开关：

| Wazero 配置 | 裸 `Call(Noop)` |
|---|---|
| `WithCloseOnContextDone(true)`（改动前的默认） | **1046 µs** |
| 不开（改动后的默认） | **97 µs** |

wazero 打开这个选项后，**每次 guest 调用**都要额外起一个 goroutine 监听 ctx 并把调用
包在可中断的执行路径里。在本机这值 950 µs/次——小页面请求时间的三分之二。

> 代价必须说清楚：关掉之后 `ctx` 只在**进入** `ExecuteContext` 时检查一次，
> 正在跑的 guest 打断不了（wazero 的 `mod.Close` 会一直等 guest 返回，对死循环只会卡住）。
> 真要掐死死循环：打开 `Wazero.CloseOnContextDone`（接受 1 ms/次），或换 `Wazy`
> ——它的引擎本身可中断，每次调用只要 ~57 µs。

## 2. 优化方案选择清单

| 方案 | 预期收益 | 改动面 | 风险 / 代价 | 什么时候选它 |
|---|---|---|---|---|
| ① 批量取数 `tf_root_json` / `tf_root_i64`（**已内置**） | 逐项 ×3.6（5.8 → 1.6 µs）；并行 ×6 | guest 一行调用 | `tf_root_i64` 只支持整数切片 | 列表/表格类页面，**首选** |
| ② 扁平参数（标量数组/字符串直接传） | 逐项 ×4；整页 ×2.4 | 宿主 1 行 + guest 5 行 | 只适合可扁平化的数据 | 数据在宿主侧已知、入口可控 |
| ③ `Wazero.CloseOnContextDone=false` | 固定 ×2.9 | 库 1 字段（已默认） | 失去「掐死运行中 guest」 | 页面可信 / 渲染短 |
| ④ 用 `Wazy` 而不是 `Wazero` | 固定 ×3.6（139 vs 495 µs） | 换类型名 | 组件能力、生态差异 | 既要能中断又要快 |
| ⑤ 实例复用池 `ReuseInstances`（**已实现**） | 固定 ×3.7（427 → 115 µs）、内存 ×42 | 1 个字段 | guest 的包级变量会跨请求保留 | 页面是点对象的纯函数（**推荐**） |
| ⑥ 关 `WithDebugInfoEnabled` / 预构造 `ModuleConfig` | 编译期、几 % | 库 | 无 | 顺带做，不是大头 |
| ⑦ 缩小 guest 线性内存（`-gc=leaking`、固定大小） | 实例化更快、GC 更少 | guest 构建参数 | 语义变化 | 大流量、页面简单 |

## 3. 三个方案（可直接抄的代码）

### 方案 1：批量取数 —— 桥上的 `tf_root_json` / `tf_root_i64`

**改之前**（`tf_item`，256 项 = 768 次宿主调用）：

```go
slice := tfRootGetPath(root, ptrOf(kItems), uint32(len(kItems)))
n := tfRootLen(slice, 0, 0)
for i := 0; i < int(n); i++ {
	kp, kl := appendKey(i)                  // ⬅ 每项 1 次
	h := tfRootGet(slice, kp, kl)           // ⬅ 每项 1 次
	appendStringify(h)                      // ⬅ 每项 2 次（探测 + 写入）
	tfDrop(h)
}
```

**改之后 A：`tf_root_json`（通用，任意数据结构）**

```go
// 一次调用完成「按路径取值 + 序列化成 JSON + 写回 guest」
raw := rootJSON(root, kItems)   // 缓冲够用时只有 1 次宿主调用

var items []int
json.Unmarshal(raw, &items)     // TinyGo 的 encoding/json 就够用
```

**改之后 B：`tf_root_i64`（数值列表，零解析）**

```go
// 整数切片直接展开成 guest 内存里的 []int64，连 JSON 都不用解析
items := rootI64(root, kItems)  // 返回 []int64；内部同样是 1 次调用
for i, v := range items {
	output = strconv.AppendInt(output, int64(i), 10)
	output = append(output, ':')
	output = strconv.AppendInt(output, v, 10)
	output = append(output, ';')
}
```

两个接口的写回约定（与 `tf_stringify` 系列一致，见 [wasm.md](wasm.md#批量取数别再逐项-tf_root_get)）：

```c
i32 tf_root_json(root, path_ptr, path_len, out_ptr, out_cap)  // 返回需要的字节数
i32 tf_root_i64 (root, path_ptr, path_len, out_ptr, out_cap)  // 返回元素个数
```

guest 侧把接收缓冲做成包级变量（高水位复用），第一次探测后，后续每次都是**一次调用**。

**实测**（256 项，串行 / 8 线程）：

| | 逐项 `tf_item` | `tf_root_json` | `tf_root_i64` |
|---|---|---|---|
| Wazero 串行 | 1.99 ms | **1.07 ms** | **0.92 ms** |
| Wazy 串行 | 1.12 ms | **0.59 ms** | **0.35 ms** |
| Wazero 8 线程 | 3.01 ms | **0.49 ms** | **0.47 ms** |
| Wazy 8 线程 | 2.73 ms | **0.08 ms** | **0.11 ms** |
| 每项成本（Wazy） | 3.71 µs | 1.65 µs | **0.72 µs** |

`tf_root_i64` 已经和「扁平参数」持平（0.72 vs 0.87 µs/项）——**数据从 root 取还是从入口
参数取，成本是一样的**；真正贵的是「取一次要过一次桥」。

### 方案 2：扁平参数 —— 让桥彻底不参与

宿主侧把「点对象」先摊平成标量数组/字符串，入口签名改成 `(ptr, len)`：

```go
// 宿主：in[0]=nil 表示不装箱 root，in[1:] 作为扁平参数传给入口
items := []int32{1, 2, 3, /* ... */}          // 或 []byte(预渲染好的片段)
err := w.Execute("RenderFlat", out, nil, items)
```

```go
// guest：
//go:wasmexport RenderFlat
func RenderFlat(ptr, n uint32) uint32 {        // []int32 → (ptr, 元素个数)
	arr := unsafe.Slice((*int32)(unsafe.Pointer(uintptr(ptr))), int(n))
	for i, v := range arr {
		output = strconv.AppendInt(output, int64(i), 10)
		output = append(output, ':')
		output = strconv.AppendInt(output, int64(v), 10)
		output = append(output, ';')
	}
	return exportBody()
}
```

**实测**：Wazero 2.11 ms → **0.88 ms**，Wazy 1.57 ms → **0.53 ms**；每项 1.5 µs，和 `tf_json`
几乎持平——所以**只要不在循环里调 `tf_*`**，JSON 还是二进制差别不大，选顺手的就行。

### 方案 3：`Wazero.CloseOnContextDone` 默认关闭（本仓库已落地）

```go
// wazero.go（Parse）
config = config.
	WithDebugInfoEnabled(true).
	WithCoreFeatures(api.CoreFeaturesV2)
// 默认不开：开了会在每次 guest 调用上多起一个监听 goroutine（97 µs → 1046 µs）
if T.CloseOnContextDone {
	config = config.WithCloseOnContextDone(true)
}
```

**实测**（本仓库 `docs/benchmark.md` 的数字已按改动后重跑）：

| | 改前 | 改后 |
|---|---|---|
| Wazero `page8`（含实例化） | 1.29 ms | **571 µs** |
| Wazero `pure256`（扁平参数） | 1.99 ms | **937 µs** |
| Wazero `noop`（纯固定开销） | 1.46 ms | **495 µs** |

取舍写在字段注释里：默认只做入口检查；要「掐死运行中的死循环」就打开它（1 ms/次），
或者直接用 `Wazy`（可中断，且每次调用只要 ~57 µs）。
两个行为都有回归测试：`wasm_cancel_test.go`。

## 4. 实例复用池（已实现）：`ReuseInstances`

固定开销里最大的一块是「每个请求新建一个模块」。池化以后，实例的
`InstantiateModule` + `_initialize` + witgo host 只做一次，之后每个请求只付
一次 `host.Call`：

```go
w := &vweb_dynamic.Wazero{
	RootAsFirstArg: true,
	ReuseInstances: true, // 打开实例池（默认关闭）
	// MaxIdleInstances: 8, // 池里保留多少空闲实例，默认 8
}
w.SetPath("./wwwroot", "render.wasm")
w.ParseFile("./wwwroot/render.wasm")
defer w.Close() // Close / 再次 Parse 会销毁池里所有实例
```

**实测**（同一台机器、`-cpu 8`、`-count 3` 取最好成绩）：

| | reuse=off | reuse=on | 提升 |
|---|---|---|---|
| Wazero `noop`（纯固定开销） | 427 µs | **115 µs** | 3.7× |
| Wazero `page8` | 517 µs | **188 µs** | 2.7× |
| Wazero `page256` | 2.03 ms | **1.53 ms** | 1.33× |
| Wazy `noop` | 153 µs | **68 µs** | 2.2× |
| Wazy `page8` | 178 µs | **124 µs** | 1.4× |
| **内存/次**（Wazero page8） | 512 KiB | **13 KiB** | 40× |

内存那一行同样重要：不再每请求分配 512 KiB 线性内存，GC 压力直接消失
（`allocs/op` 110 → 10）。

### 它是怎么保证不串味的

| 层面 | 处理 |
|---|---|
| 宿主侧句柄（`tf_lookup`/`tf_call`/`tf_root_*`） | 每个请求结束时 `releaseModule` 把该 module 的 scope 整个删掉 |
| root 对象 | `clearRoot` + 句柄 `drop`，下一个请求看不到上一个的点对象（有测试） |
| 最近的错误 | `setErr(mod, nil)` |
| 出错/被取消的实例 | `ok=false` 或 `mod.IsClosed()` → 直接销毁，不放回池 |
| Parse 换代 / Close | 旧池 `closeAll`：关闭所有空闲实例，绑定旧 runtime 的实例不会跨代 |
| guest 自己的状态 | **不隔离**：package 级变量、TinyGo 堆会跨请求保留 |

最后一行是使用前提：**页面必须是「点对象的纯函数」**——渲染只依赖入参，
不累积跨请求状态（计数器、全局缓存、模块级连接池都属于雷区）。所以
`ReuseInstances` 默认关闭，需要显式打开。

为什么不用 `sync.Pool`：它会在 GC 时静默丢弃对象，被丢掉的实例没人 `Close`，
wasip2 host 的后台 goroutine、预打开的文件描述符、线性内存就都泄漏了。
这里用的是「有界空闲表 + 显式关闭」（`instancepool.go`），每份实例的生命周期都有归属。

## 5. 还能再压吗

- **每请求仍然要付一次 `host.Call`**：Wazero ~115 µs、Wazy ~68 µs（空入口）。
  再往下就是 wazero/wazy 的调用开销本身，页面侧已经没什么可做的了。
- **缩小线性内存**：本 guest 每个实例 512 KiB；TinyGo 用 `-gc=leaking` 或固定
  `-heap-size` 能减少初始化与 GC 开销，池化后这类开销只在池里的实例上付一次。
- **输出缓冲预分配**：`var output = make([]byte, 0, 4096)`，避免每个实例从 0 开始 `grow`。
- **组件形态（component）**：批量取数同样可用（WIT 的 `tf-root-json` / `tf-root-i64`，
  见 [wasm.md](wasm.md#component-形态仅-wazy)），省掉了句柄往返；但组件形态不走实例池
  （每次都要 `component.Instantiate`），固定开销比 core 形态高，适合页面少而重的场景。

## 6. 复现

```bash
# 1) 四种取数策略的对比（本页 §1.1 / §1.2 的表）
go test -run '^$' -bench BenchmarkWasmStrategy -benchmem -cpu 1,8 -benchtime 300ms -count 3 -timeout 0 ./ \
    > testdata/bench/results/strategies.txt

# 2) 实例复用池 off/on 的对比（本页 §4 的表）
go test -run '^$' -bench BenchmarkWasmReuse -benchmem -cpu 8 -benchtime 200ms -count 3 -timeout 0 ./ \
    > testdata/bench/results/reuse.txt

# 3) 一致性：四种策略 + 五个引擎的输出必须逐字节相同
go test -run 'TestWasmStrategyParity|TestBenchWorkloadParity' -v ./

# 4) 实例池行为（复用/隔离/并发/换代/Close）
go test -run 'Test_reuse' -v ./

# 5) 取消语义（默认只做入口检查；打开 CloseOnContextDone 才能打断死循环）
go test -run 'Test_wazero_ContextCancel|Test_wazy_ContextCancel' -v ./
```

> `§1.3` 的「裸 Call / 实例化」拆分用一次性诊断测得（复用实例后直接 `fn.Call(ctx)`）；
> 因为要拿到已实例化的模块，它不属于常规基准，这里只给结论。
> 换机器重跑时请更新本页数字，并把 `strategies.txt` 一起提交。
