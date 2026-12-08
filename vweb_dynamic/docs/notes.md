# 注意事项与常见坑

这份清单全部来自**可见行为**，建议接项目前先扫一遍。

## 1. 入口名（`Execute` 的 name）在两类引擎里含义不同

| 引擎 | 规则 |
|---|---|
| `Template` | **忽略**该参数，执行整份文件模板 |
| `Ixgo` / `Yaegi` / `Yaegi2` | 文件头 `// entryName=` **优先**；未设置时把该参数当**文件名**推导（`x.go` → `X`，`index.*` 或无扩展名 → `Main`） |
| `Wazero` / `Wazy`（core） | 该参数优先；为空时按 `pagePath` 推导（`add.wasm` → `Add`） |
| `Wazy`（component） | 该参数优先；为空时用 `render` |

```go
// Go 页面：以为在调 abc，其实推导出 Main（"abc" 没有扩展名 → 当目录）
pg.Execute("abc", &out)   // ❌ 通常不是你要的
pg.Execute("", &out)      // ✅ 靠文件头 // entryName=abc
```

## 2. `TemplateFunc` 的注入时机：三类引擎各不相同

| 引擎 | 注入时机 | 之后新增函数？ |
|---|---|---|
| `Template` | 每次 `Parse` 全量注入 | ✅ 下次 `Parse` 生效 |
| `Ixgo` | 进程内**首次** `Parse`（`ixgoOnce`） | ❌ 需要重新起进程 |
| `Yaegi` | 进程内**首次** `Parse`（`yaegiOnce`） | ❌ 同上 |
| `Yaegi2` | 进程内**首次** `Parse`（生成 `this` 包 + 原生表） | ❌ 同上 |
| `Wazero` / `Wazy`(core) | `Parse` 时注册 `env` 模块，**调用时**查表 | ✅ 立即生效 |
| `Wazy`(component) | 每次 `Execute` 注册导入，**调用时**查表 | ✅ 立即生效 |

**结论**：用解释器引擎时，`TemplateFunc`/`ExtendPackage` 必须在**第一次 `Parse` 之前**完成。

## 3. 并发模型

| 引擎 | `Parse*` / `Close` 与 `Execute` |
|---|---|
| `Template` | 写操作期间不要并发 `Execute`；解析后并发安全 |
| `Ixgo` | `SetPath` 可与 `Execute` 并发；`Parse*` 原子换快照（失败保留旧的）；并发 `Execute` 借用独立 Interp，超过 `MaxConcurrency` 排队 |
| `Yaegi` / `Yaegi2` | `Parse*` / `Close` 期间不要并发 `Execute`；解析后并发安全（快照 + `atomic.Pointer`） |
| `Wazero` / `Wazy` | `Execute*` 持读锁贯穿整个调用，`Parse` / `Close` 持写锁——两者互斥，其余全部可并发 |

`Ixgo` 额外注意：页面代码**不能**让 goroutine 活过入口函数返回。ixgo 的 `RunFunc` 不会等待页面
`go` 出去的 goroutine，`Execute` 一返回 Interp 就被归还池子，下一个请求可能立刻借走它 ——
两个请求于是在同一份 `globals` / 函数表 / icall 桩位上并发读写（包级变量串号、方法调到别的页面、
后台 goroutine 里的 panic 直接崩进程）。

`Ixgo.GoroutinePolicy` 三态决定 `Parse*` 遇到 `go` 语句怎么办（零值即默认）：

| 取值 | 行为 |
|---|---|
| `GoroutineReject`（零值） | 拒绝解析，返回 `ErrPageGoroutine`（带 `file:line:col`），旧快照继续服务 |
| `GoroutineWarn` | `log.Printf` 打一行带位置的告警，然后**照常解析**（存量页面过渡用） |
| `GoroutineAllow` | 完全放行，不做检查（确认页面在返回前 join 了所有 goroutine 才用） |

未知取值按 `GoroutineReject` 处理（fail closed）。

## 4. `ctx` 能不能真的中断执行

| 引擎 | 行为 |
|---|---|
| `Template` | 只做入口检查，`text/template` 不检查取消 |
| `Ixgo` | 只做入口检查（`ExecuteContext` 开头 `ctx.Err()`） |
| `Yaegi` | 入口检查 + `Eval` 期用 `ctx`；执行阶段不中断 |
| `Yaegi2` | `plugin.Call(ctx, …)` 带 ctx；**只有安全模式且 `Options` 打开 `Cancel` 才真正中断**（`vm.ErrCanceled`） |
| `Wazero` | 默认只做入口检查（`ctx.Err()`）；打开 `Wazero.CloseOnContextDone` 才由运行时在每次调用上监听 ctx、中断 guest（含死循环），代价约 1 ms/次 |
| `Wazy` | guest 循环始终可被 ctx 打断（无需配置）；`CloseOnContextDone=true` 再加"取消即关闭实例" |

`Execute`（不带 ctx 的那个）会从 `in[0].(vweb.DotContexter)` 取 ctx——请求断开时想放弃渲染，
就要把带 ctx 的点对象传进来。

## 5. WASM 的返回体必须放包级变量

```go
var output []byte   // ✅ 包级
func Main() uint32 {
	// output = ... ; return ptrOf(output)
	// ❌ 如果 output 是局部切片，render 返回后会被 GC 回收，宿主读到脏数据
}
```

## 6. WASM 的 root 对象必须是指针

`tf_root_set_path` / `tf_root_call` 改字段需要**可寻址**：

```go
w.Execute("Main", &out, &Page{...})  // ✅ *Page
w.Execute("Main", &out, Page{...})   // ❌ struct 值不可 set
```

另外 `RootAsFirstArg=false`（默认）时，`in[0]` 也会被传给入口函数——复杂对象会扁平化失败，
这也是推荐 `RootAsFirstArg=true` 的原因。

## 7. WASM：`_start` 与 `proc_exit`

- 本包实例化时**关闭了自动 `_start`**，只在 `Execute` 里显式调用一次（避免 command 模块
  `main()` 跑两遍）。
- 如果 guest 的 `_start` 调 `proc_exit(0)`，模块会被关闭，后续入口调用无意义——本包会返回
  `module closed by proc_exit during _initialize/_start …`。
  这类 guest 属于 command 风格，不能当模板用（请用 `_initialize` / c-shared 形态）。

## 8. 组件（component）的三个硬约束

1. 组件里**不允许裸 `env` 导入**：`wasm-tools component new` 会直接失败。`tf_*` 必须写成
   WIT 接口（见 `wit/vweb-dynamic.wit`）。
2. WIT 里 `wasi:*@0.2.12` 必须与 `wit/deps/` 里的包**精确一致**（`component embed` 不接受更低
   版本）；运行时侧按语义化版本兼容，不需要 `--import-name`。
3. 组件只有 `Wazy` 支持；`Wazero` 会在 `Parse` 阶段报错。

## 9. 沙箱的能力边界

- `Template` / `Ixgo` / `Yaegi` **没有沙箱**：页面是宿主进程内的代码/模板，能力等于宿主。
  只在你信任页面来源时使用。
- `Yaegi2.Host`（安全模式）才提供 import 限制、CPU/内存/goroutine/栈/载入时间上限、
  环境变量副本、`Mounts`、`os.Exit` → panic。
- WASM 的隔离来自运行时：`MemoryLimitPages`、`TableLimitElements`、FS 挂载、
  `ComponentStdout/Stderr/Env/Args`。**`MemoryCapacityFromMax` 必须同时给
  `MemoryLimitPages`**，否则模块未声明 max 时会按 4GiB 预分配（本包会拒绝这种组合）。
- 组件形态的 WASI 只把「通道」做成具名字段（stdio/env/args/FS/http/cwd + 响应体上限）；
  网络（`AllowTCP`/`AllowUDP`）由 `Wazy.ComponentNetwork` 决定：零值 `Auto` 时
  `SetPath` 的 page 里带 `sandboxie`（不区分大小写）的页面禁止，其余放行；要强制
  放行/禁止分别设 `ComponentNetworkAllow` / `ComponentNetworkDeny`。
  放行 = 无地址白名单的真实网络（DNS + 任意 TCP/UDP，含内网与云元数据），
  只应在信任 guest 时使用；`Dialer`/`ResolveIP`/`Listen`/`ListenPacket` 这类测试
  注入口不做字段，需要时用 `ComponentWASITweak`（它在网络策略之后执行，可覆盖）。
  禁止时 `wasi:http/outgoing-handler` 也一并被拦（注入拒绝出网的 `HTTPClient`），
  而 `ExecuteHTTP`（incoming-handler）不受影响。
  **该策略只作用于组件形态**：core module 的 `wasip2` host 始终注册 `wasi:sockets`。
  `ComponentHTTP` 只影响 `Execute`（outgoing）与 `ExecuteHTTP`（incoming），
  组件导出 `wasi:http/incoming-handler` 后必须走 `ExecuteHTTP` 才有人驱动。

## 10. 文件里的路径都被 `rootPath` 约束

`SetPath(root, page)` 之后：

- 文件头 `// file=` 的相对路径按页面所在目录解析，绝对路径也**以 rootPath 为根**；
- 越界（`../..`）会被清理回根目录，读不到宿主其它位置；
- WASM 的 FS 挂载默认也是把 `rootPath` 挂到 guest 的 `/`。

## 11. 缓存与磁盘写入

| 引擎 | 落盘位置 |
|---|---|
| `Wazero` / `Wazy`(core) | `<rootPath>/.cache`（编译缓存，两个后端各一个子目录） |
| `Yaegi2` | `<rootPath>/src/vweb_dynamic/pages/<name>_<hash>/` + `<rootPath>/src/vweb_dynamic/this/this.go` |

部署到只读文件系统时：WASM 用 `Wazy.ReadOnlyCache`（或不设 `rootPath`），Yaegi2 需要可写目录。

## 12. 其它小坑

- `out` 传 `nil` 会立刻报错，别指望“只算不输出”。
- `Parse` 失败**不会**破坏上一次成功的解析结果（各引擎都是「成功才替换快照」）。
- `Template` 引擎会跳过签名不合法的 `TemplateFunc`（0 个返回值，或两个返回值但第二个不是
  `error`）：`Recv` / `Register` / `Delete` 在模板里是未定义的；解释器与 WASM 引擎不受影响。
- 用 `Yaegi2` 时 `Host` / `Native` / `Modes` 必须在 `Parse` 之前设好。
- 用 `Ixgo` 时 `MaxConcurrency` 别调太大（太大有耗尽 ixgo icall 槽位的风险，槽位耗尽
  ixgo 会 `log.Fatalf`）。
- 用 `Ixgo` 时页面里写 `go func(){...}()` 默认会被 `Parse*` 拒绝（`errors.Is(err, ErrPageGoroutine)`）。
  存量页面想先观察就设 `GoroutinePolicy = GoroutineWarn`（只告警不拒绝），确认页面在入口函数
  返回前 join 了所有 goroutine 再设 `GoroutineAllow`，代价自负。
- `Wazy` 的组件入口名区分大小写：WIT 导出是 `render`，写 `Render` 会得到「没有导出入口」。