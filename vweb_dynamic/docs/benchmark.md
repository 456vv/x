# 引擎性能基准：template / yaegi / yaegi2 / wazero / wazy

> 本文由 [`internal/benchreport`](../internal/benchreport/main.go) 从 `go test -bench` 的输出自动生成，
> 数字可复现（命令见文末）。**同一份工作、逐字节相同的输出**是这些表格能横向对比的前提，
> 由 [`TestBenchWorkloadParity`](../bench_test.go) 守住。

## 测试环境

| 项 | 值 |
|---|---|
| CPU | Intel(R) Core(TM) i7-4700MQ CPU @ 2.40GHz |
| 操作系统 / 架构 | `windows/amd64` |
| Go | `go1.27.3` |
| GOMAXPROCS 上限 | 8（并行基准按 1/2/4/8 各跑一遍） |
| 运行时依赖 | wazero `v1.12.0`、wazy `v0.8.2`、yaegi `v0.16.3`、yaegi `v2.0.1` |
| 计时 | `go test -bench`，`-benchmem`，`-count 3` 取最好成绩 |

> 这是一台 2013 年的 4 核 8 线程笔记本，用标准库基准校准比现代台式机慢约 5 倍。
> **请以「相对最快」和「引擎之间的倍数」为主**，绝对耗时换台机器就会变。
> WASM 的数字波动更大：每次 `Execute` 都要分配一块线性内存（512 KiB），受 GC 与内存带宽影响。

## 负载定义

五个引擎各自用**自己最自然的写法**完成同一件事：把「标题 + 列表」渲染成 `T|0:1;1:2;...;`。
页面源码、guest 源码与上次跑出来的原始数据都在 [`testdata/bench/`](../testdata/bench)：

| 负载 | 页面 | 数据 | 说明 |
|---|---|---|---|
| `page8` | 五个引擎各一份等价页面 | `Title="T"` + 8 项 | 小页面，固定开销占比高 |
| `page256` | 同上 | `Title="T"` + 256 项 | 逐项开销可见 |
| `pure256` | 纯执行页面（无字段查找） | 256 项数组 | 点对象→页面的桥不参与逐项循环 |

各引擎的点对象访问方式（这就是它们之间的真实差异）：

| 引擎 | page8 / page256 | pure256 |
|---|---|---|
| `Template` | `{{range $i,$v := .Items}}`（text/template 反射逐项取值） | `{{range $i,$v := .}}` |
| `Yaegi` / `Yaegi2` | `this.Get` 取一次字段，再 `items.([]int)` 原生遍历 | `dot.([]int)` 原生遍历 |
| `Wazero` / `Wazy` | `tf_root_get_path` + `tf_root_get` + `tf_stringify` 逐项取值 | `[]int32` 扁平参数，guest 内直接遍历 |

> WASM 的 `tf_*` 桥每取一个值都要过一次宿主反射 + `fmt.Sprint`，所以 `page*` 里 WASM 的逐项成本
> 明显高于 `pure256`；这是桥的成本，不是 VM 的成本（两者相减即可分离，见下面的「每项 / 固定开销」）。
> 想把这部分压下去，见 [wasm-performance.md](wasm-performance.md)：批量取数把每项 6.3 µs 降到 2.1 µs，
> 扁平参数降到 1.5 µs，关掉 Wazero 每次调用上的 ctx 监听还能再省 ~1 ms 固定开销。

**读表指南**：`ns/op` 是「渲染一次页面」的墙钟耗时（越小越好）；「相对最快」是把同一列最快的引擎
记为 1.00× 后各引擎的倍数；「每项 / 固定开销」由 `page8` 与 `page256` 两点线性反推，
把「一次执行的固定成本」和「每一项的边际成本」分开看。

## 1. 载入（Parse）：热重载一次页面的成本

`Parse*` 是「改完页面立刻生效」的代价：构造引擎 + 解析 + 编译 + 发布快照。
每轮都新建实例（等价于热重载），编译缓存与 yaegi2 的生成物在预热阶段已建好。

| 引擎 | 载入一次 | 次/秒 | 内存/次 | 分配/次 | 相对最快 |
|---|---|---|---|---|---|
| `Template`（text/template） | 1.14 ms | 878 | 18.3 KiB | 96 | 1.00× |
| `Yaegi`（yaegi v1 解释器） | 16.16 ms | 62 | 2.3 MiB | 17445 | 14.19× |
| `Yaegi2`（yaegi v2，页面包） | 394.20 ms | 3 | 1.0 MiB | 9860 | 346.00× |
| `Wazero`（core WASM） | 155.28 ms | 6 | 17.3 MiB | 77739 | 136.29× |
| `Wazy`（core WASM） | 177.98 ms | 6 | 8.4 MiB | 82186 | 156.22× |

## 2. 执行（串行 / 解释执行）

单 goroutine 连续调用 `Execute`，等价于「一个请求接一个请求」的解释执行成本。

| 引擎 | page8 | page256 | pure256 | page256 每项 | page256 固定 |
|---|---|---|---|---|---|
| `Template`（text/template） | 20.76 µs | 518.58 µs | 535.24 µs | 2.01 µs | 4.70 µs |
| `Yaegi`（yaegi v1 解释器） | 88.25 µs | 1.70 ms | 1.63 ms | 6.48 µs | 36.39 µs |
| `Yaegi2`（yaegi v2，页面包） | 48.12 µs | 384.96 µs | 348.23 µs | 1.36 µs | 37.25 µs |
| `Wazero`（core WASM） | 562.24 µs | 2.12 ms | 920.01 µs | 6.27 µs | 512.05 µs |
| `Wazy`（core WASM） | 211.67 µs | 1.62 ms | 464.93 µs | 5.66 µs | 166.39 µs |

吞吐（次/秒，越大越好）：

| 引擎 | page8 | page256 | pure256 |
|---|---|---|---|
| `Template`（text/template） | 48.2k | 1.9k | 1.9k |
| `Yaegi`（yaegi v1 解释器） | 11.3k | 590 | 615 |
| `Yaegi2`（yaegi v2，页面包） | 20.8k | 2.6k | 2.9k |
| `Wazero`（core WASM） | 1.8k | 472 | 1.1k |
| `Wazy`（core WASM） | 4.7k | 619 | 2.2k |

相对最快（倍数越小越快，1.00× 为该负载最快）：

| 引擎 | page8 | page256 | pure256 |
|---|---|---|---|
| `Template`（text/template） | 1.00× | 1.35× | 1.54× |
| `Yaegi`（yaegi v1 解释器） | 4.25× | 4.41× | 4.67× |
| `Yaegi2`（yaegi v2，页面包） | 2.32× | 1.00× | 1.00× |
| `Wazero`（core WASM） | 27.09× | 5.50× | 2.64× |
| `Wazy`（core WASM） | 10.20× | 4.20× | 1.34× |

## 3. 执行（并行 / `RunParallel`）

`b.RunParallel` 让固定数量的 goroutine 同时 `Execute`（同一引擎实例），
`-cpu 1,2,4,8` 改变 GOMAXPROCS。表里是 ns/op（墙钟时间），越小吞吐越高。
加速比 = 「串行基线」/「8 线程并行」，基线取第 2 节的 page 串行成绩（GOMAXPROCS=8）。

### page8 —— 结构体点对象（Title + 8 项）→ 一次完整页面渲染

| 引擎 | 串行基线 | 2 线程 | 4 线程 | 8 线程 | 加速比(8线程/串行) | 并行效率 |
|---|---|---|---|---|---|---|
| `Template`（text/template） | 20.76 µs | 11.85 µs | 5.46 µs | 4.22 µs | 4.92× | 62% |
| `Yaegi`（yaegi v1 解释器） | 88.25 µs | 52.47 µs | 31.33 µs | 24.14 µs | 3.66× | 46% |
| `Yaegi2`（yaegi v2，页面包） | 48.12 µs | 32.71 µs | 16.85 µs | 10.12 µs | 4.76× | 59% |
| `Wazero`（core WASM） | 562.24 µs | 776.62 µs | 503.34 µs | 324.60 µs | 1.73× | 22% |
| `Wazy`（core WASM） | 211.67 µs | 125.33 µs | 112.78 µs | 135.47 µs | 1.56× | 20% |

### page256 —— 结构体点对象（Title + 256 项）→ 观察逐项开销

| 引擎 | 串行基线 | 2 线程 | 4 线程 | 8 线程 | 加速比(8线程/串行) | 并行效率 |
|---|---|---|---|---|---|---|
| `Template`（text/template） | 518.58 µs | 282.42 µs | 169.44 µs | 97.17 µs | 5.34× | 67% |
| `Yaegi`（yaegi v1 解释器） | 1.70 ms | 1.11 ms | 804.64 µs | 415.20 µs | 4.08× | 51% |
| `Yaegi2`（yaegi v2，页面包） | 384.96 µs | 226.63 µs | 163.94 µs | 92.21 µs | 4.17× | 52% |
| `Wazero`（core WASM） | 2.12 ms | 2.39 ms | 2.66 ms | 2.94 ms | 0.72× | 9% |
| `Wazy`（core WASM） | 1.62 ms | 1.78 ms | 2.43 ms | 2.49 ms | 0.65× | 8% |

### pure256 —— 点对象就是 256 项数组（WASM 走扁平参数）→ 纯引擎执行

| 引擎 | 串行基线 | 2 线程 | 4 线程 | 8 线程 | 加速比(8线程/串行) | 并行效率 |
|---|---|---|---|---|---|---|
| `Template`（text/template） | 535.24 µs | 280.07 µs | 162.23 µs | 101.36 µs | 5.28× | 66% |
| `Yaegi`（yaegi v1 解释器） | 1.63 ms | 919.42 µs | 634.97 µs | 466.20 µs | 3.49× | 44% |
| `Yaegi2`（yaegi v2，页面包） | 348.23 µs | 257.26 µs | 152.15 µs | 86.24 µs | 4.04× | 50% |
| `Wazero`（core WASM） | 920.01 µs | 562.27 µs | 452.17 µs | 303.67 µs | 3.03× | 38% |
| `Wazy`（core WASM） | 464.93 µs | 223.98 µs | 143.37 µs | 84.62 µs | 5.49× | 69% |

> 并行效率 = 加速比 / 8。超过 100% 说明并行运行时 GC/调度反而让单次更快（基准噪声），
> 低于 50% 说明瓶颈不在 CPU：WASM 的每请求实例化（分配一块线性内存）是典型例子。

## 4. 汇总：几何平均相对成本

把三组执行负载的「相对最快倍数」做几何平均（越小越好），用来一眼看整体量级。

| 引擎 | 几何平均相对成本 | 说明 |
|---|---|---|
| `Template`（text/template） | 1.27× | 纯模板页面最快；页面只能是模板语法 |
| `Yaegi2`（yaegi v2，页面包） | 1.32× | Go 页面 + 沙箱/上限，比 v1 快数倍 |
| `Wazy`（core WASM） | 3.85× | 强隔离 + 组件支持；实例化比 wazero 便宜 |
| `Yaegi`（yaegi v1 解释器） | 4.44× | Go 页面可用，但逐项成本最高 |
| `Wazero`（core WASM） | 7.33× | 强隔离；每次执行要实例化模块，小页面固定成本高 |

## 结论

### 数据速览

- **page8**：最快 Template（20.76 µs），最慢 Wazero（562.24 µs），相差 27.1 倍。
- **page256**：最快 Yaegi2（384.96 µs），最慢 Wazero（2.12 ms），相差 5.5 倍。
- **pure256**：最快 Yaegi2（348.23 µs），最慢 Yaegi（1.63 ms），相差 4.7 倍。
- **WASM 的固定成本**：page8 里 Wazero 562.24 µs、Wazy 211.67 µs，几乎全是「每次 Execute 新建模块实例」的成本；
  大页面（page256）与纯执行（pure256）能把它摊薄，所以 WASM 页面适合「一次渲染输出更多内容」，不适合大量极小页面。
- **点对象桥的代价**（page256 / pure256）：Template 0.97×、Yaegi 1.04×、Yaegi2 1.11×、Wazero 2.30×、Wazy 3.47×。
  倍数越大，说明「逐项从点对象取值」越贵；Go 页面用类型断言、WASM 用扁平参数都能把它降到接近 1×。
- **并行扩展**（page256，8 线程 / 串行）：Template 5.3×、Yaegi 4.1×、Yaegi2 4.2×、Wazero 0.7×、Wazy 0.6×。
  受物理核数（4 核 8 线程）与 GC 影响，实际到不了 8×；WASM 每请求新建实例，内存分配压力更大。
- **选型**：只渲染模板 → `Template`；页面要写 Go → `Yaegi2`（比 `Yaegi` 快数倍，还能开安全模式）；
  页面来自不可信来源 / 要多语言 → `Wazero` 或 `Wazy`（WASM），并接受每请求一次实例化的固定成本。

### 怎么用这些数字

1. **模板最省，Go 页面看 Yaegi2**：`page8` 上 `Template` 比 `Yaegi2` 快 2.3 倍、比 `Yaegi` 快 4.3 倍；
   但页面一大（`page256`）`Yaegi2` 反超 `Template` 1.3 倍——text/template 每个动作都要走反射，
   而 Go 页面里 `items.([]int)` + `strconv.AppendInt` 是原生代码。
2. **`Yaegi`（v1）已经不是首选**：同一份页面，v2 在 `page256` 上快 4.4 倍，
   而且 v2 才有安全模式（`Yaegi2.Host`）、载入期检查与资源上限。
3. **WASM 的成本是「每请求一次实例化」**：`page8` 里 `Wazero` 562.24 µs、`Wazy` 211.67 µs，
   几乎全是新建模块实例（含 512 KiB 线性内存）的钱；`pure256` 把这块摊薄后，
   `Wazy` 只比 `Yaegi2` 慢 1.3 倍。所以 WASM 页面要**一次渲染更多内容**，别做大量极小页面。
4. **WASM 的并行要看用哪种取数方式**：`pure256`（扁平参数）能跑满多核；
   `page256`（逐项 `tf_*`）几乎不涨甚至倒退——`tf_*` 的句柄表是引擎级共享的
   （`envHandleTable.mu`），每个取值都要抢同一把锁。要么批量取（`tf_stringify_json` 一次拿整段 JSON），
   要么把数据用扁平参数传进去。
5. **热重载成本差几个数量级**：`Template` 1.14 ms、`Yaegi` 16.16 ms、`Yaegi2` 394.20 ms、`Wazero` 155.28 ms、`Wazy` 177.98 ms。频繁改页面时这一点比执行快慢更影响体验；
   WASM 的载入成本主要在重建 Runtime + wasip2 Host（每次 Parse 十几 MiB 分配）。

## 复现

```bash
# 1) 一致性：五个引擎的输出必须逐字节相同（否则下面的数字不可比）
go test -run TestBenchWorkloadParity -v ./

# 2) 载入成本（10 次 Parse，GOMAXPROCS=8）
go test -run '^$' -bench BenchmarkParse -benchmem -cpu 8 -benchtime 10x -count 3 -timeout 0 ./ \
    > testdata/bench/results/parse.txt

# 3) 执行成本（串行 + 并行 1/2/4/8 线程）
go test -run '^$' -bench BenchmarkExecute -benchmem -cpu 1,2,4,8 -benchtime 200ms -count 3 -timeout 0 ./ \
    > testdata/bench/results/exec.txt

# 4) 用原始数据生成这份文档
go run ./internal/benchreport \
    -in testdata/bench/results/parse.txt \
    -in testdata/bench/results/exec.txt \
    -out docs/benchmark.md
```

> 上面两条命令的原始输出已经放在 [`testdata/bench/results/`](../testdata/bench/results)，
> 只想重新排版/换算成别的机器数字时，直接跑第 4 步即可。
> Windows `cmd.exe` 会吃掉 `-run '^$'` 里的 `^`，请改用 `-run=ZZZNOMATCH`。
> WASM 的 guest 源码与构建命令见 [`testdata/bench/guest.go`](../testdata/bench/guest.go) 与
> [`testdata/bench/readme.md`](../testdata/bench/readme.md)；换机器重跑即可得到该机器的数字。
