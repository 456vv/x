# WASM 页面

`Wazero` 与 `Wazy` 把 WebAssembly 模块当成「页面」：`Parse*` 载入模块，`Execute` 调用导出，
渲染结果写进 `out`。**guest 侧 ABI 在两个后端完全一致**，同一份 `.wasm` 两边都能跑。

## 两种形态

| | core module | component |
|---|---|---|
| 二进制头 | `00 61 73 6D 01 00 00 00` | `00 61 73 6D 0D 00 01 00` |
| 宿主 API | `InstantiateModule` | `component.Instantiate` |
| 与宿主通信 | 裸导入 `env.tf_*` | WIT 接口 `vweb:dynamic/env` |
| 入口返回 | `(ptr,len)` 描述符 | WIT `string` |
| 支持后端 | Wazero / Wazy | **仅 Wazy** |

`Wazy` 按 magic 自动分流；`Wazero` 遇到 component 会在 `Parse` 阶段直接报错
（`wazero 不支持 WebAssembly 组件模型（component）…`）。

## core 形态

### 入口约定

```wat
;; guest 导出：Main() -> i32，返回指向 {ptr,len} 描述符的指针
(func (export "Main") (result i32) ...)
;; 宿主把该地址上的 (ptr,len) 按 Canonical ABI 读成 []byte，写进 out
```

- 返回值必须是**包级变量**指向的缓冲（局部切片会被 GC 回收，宿主读到脏数据）。
- 也可以导出 `_initialize`（组件风格初始化，`Execute` 会先调用它）；不要导出会
  `proc_exit(0)` 的 `_start`——那会关闭模块，本包会返回明确错误。
- 入口名：`Execute(name, ...)` 的 `name` 优先；为空时按 `pagePath` 推导
  （`add.wasm` → `Add`，`index.wasm` → `Main`）。

### `env.tf_*` 桥（17 个导入）

| 导入 | 签名（core） | 语义 |
|---|---|---|
| `tf_protocol_version` | `() -> i32` | 桥协议版本，当前恒为 1 |
| `tf_lookup` | `(namePtr, nameLen) -> i64` | `TemplateFunc[name]` → 句柄（0 失败） |
| `tf_call` | `(handle, argsPtr, argsLen) -> i64` | 调函数，参数是 JSON 数组，返回结果句柄 |
| `tf_drop` | `(handle) -> ()` | 提前释放句柄（宿主返回时也会统一回收） |
| `tf_stringify` | `(handle, outPtr, outCap) -> i32` | 渲染成文本；语义见下 |
| `tf_stringify_json` | `(handle, outPtr, outCap) -> i32` | 渲染成 JSON |
| `tf_last_error` | `(outPtr, outCap) -> i32` | 最近一次错误文本；`0`=无错，`0xFFFFFFFF`=写失败 |
| `tf_root_handle` | `() -> i64` | 本次调用传入的 root 对象句柄（无则 0） |
| `tf_root_get` | `(root, keyPtr, keyLen) -> i64` | 取字段（map/slice/struct） |
| `tf_root_set` | `(root, keyPtr, keyLen, valPtr, valLen) -> i32` | 写字段（值是 JSON） |
| `tf_root_has` | `(root, keyPtr, keyLen) -> i32` | 是否存在 |
| `tf_root_len` | `(root, keyPtr, keyLen) -> i32` | 长度（map/slice/array/string） |
| `tf_root_get_path` | `(root, pathPtr, pathLen) -> i64` | 按 `a.b.c` 路径取 |
| `tf_root_set_path` | `(root, pathPtr, pathLen, valPtr, valLen) -> i32` | 按路径写 |
| `tf_root_call` | `(root, methodPtr, methodLen, argsPtr, argsLen) -> i64` | 调 root 的方法 |
| `tf_root_json` | `(root, pathPtr, pathLen, outPtr, outCap) -> i32` | **批量**：一次拿整段 JSON，见下 |
| `tf_root_i64` | `(root, pathPtr, pathLen, outPtr, outCap) -> i32` | **批量**：整数切片 → 连续 `int64` |

`tf_stringify`/`tf_stringify_json` 的写回语义：

- `outCap == 0` 时**只返回需要的长度**（用于探测，不写入）；
- `need <= outCap` 时写入并返回 `need`；
- `need > outCap` 时返回 `need`，guest 扩容后重试。

### 批量取数：别再逐项 `tf_root_get`

逐项取值是「每项 3 次宿主调用」（`tf_root_get` + `tf_stringify` 探测 + 写入），
256 项就是 768 次调用，而且每次都抢 `envHandleTable` 的全局锁——并行时还会互相拖慢。
两个批量接口把「整段数据」压成一次调用（`docs/wasm-performance.md` 有完整对比）：

```go
// 通用：任意值 → JSON（路径为空表示整个 root）
// 一次调用完成「取值 + 序列化 + 写回」，缓冲够用时不用探测
n := tfRootJSON(root, pathPtr, pathLen, bufPtr, bufCap)
if n > int(bufCap) { /* 扩容后重试一次 */ }

var items []int
json.Unmarshal(buf[:n], &items)

// 数值列表：整数切片 → 连续 int64（小端），零解析
count := tfRootI64(root, pathPtr, pathLen, bufPtr, bufCap) // 返回元素个数
nums := unsafe.Slice((*int64)(unsafe.Pointer(uintptr(bufPtr))), count)
```

| 接口 | 返回 | 语义 |
|---|---|---|
| `tf_root_json` | 需要的**字节数** | 与 `tf_stringify_json` 相同的写回约定（探测/写入/重试），出错 `0xFFFFFFFF` |
| `tf_root_i64` | **元素个数** | `count*8 <= outCap` 时写入全部元素；否则只返回个数（`outCap=0` 即探测）；出错 `-1` |

- `tf_root_i64` 只接受整数元素（`int*` / `uint*`，切片或数组）；`[]float64`、`[]string`
  这类请走 `tf_root_json`，错误信息里会点名。
- **两种形态都有**：
  - core module 走 `env` 裸导入（上面两个）；
  - component 走 WIT（`wit/vweb-dynamic.wit`）里的
    `tf-root-json: func(root: u64, path: string) -> string` 与
    `tf-root-i64: func(root: u64, path: string) -> list<s64>`，
    语义一一对应（组件形态没有 `tf-last-error`，取不到时返回空串 / 空列表）。
  - 两种形态共用 `envbridge.go` 的取值逻辑（`getByPath` / `valueToJSON` /
    `integerSliceToInt64`），行为不会漂移。
- guest 侧建议把接收缓冲做成包级变量（高水位复用），这样第二次起就是**一次调用**。

### 传模板点对象：`RootAsFirstArg`

```go
w := &vweb_dynamic.Wazy{RootAsFirstArg: true}
w.Execute("Main", &out, dot)  // dot 被 box 成 root 句柄，guest 用 tf_root_handle() 取
```

- `true`（推荐）：`in[0]` 只当 root；`in[1:]` 传给入口函数。
- `false`（默认）：`in` 全部传给入口函数（必须能被扁平化：标量 / string / 标量 slice），
  同时 `in[0]` 也 box 成 root。
- root 必须是**指针**，否则 `tf_root_set_path` 改不到字段（struct 值不可寻址）。

### WASI 支持

| WASI | 支持 |
|---|---|
| `wasi_snapshot_preview1` | ✅ 两个后端都内置 |
| `wasi:io / clocks / random / filesystem / sockets / tls / http @0.2.x`（core 形态） | ✅ 由 `internal/{wazero,wazy}/wasip2` 提供 |
| `wasi:cli/*`（core 形态） | ✅ 最小实现：env/args 空、`exit` 触发 trap、stdio → discard、terminal → none |
| 组件里的全部 WASI 0.2 | ✅ 由 `component.WithWASI` 提供 |

> WASIp2 的 core host 是 `internal/wazero/wasip2` 的镜像副本（96 个文件），两棵树靠
> `internal/wazy/wasip2/doc.go` 里写明的规则保持同步；版本列表覆盖 `0.2.0`–`0.2.12`。

## component 形态（仅 Wazy）

契约见 `wit/vweb-dynamic.wit`：

```wit
package vweb:dynamic@0.1.0;

interface env {
  tf-protocol-version: func() -> u32;
  tf-lookup: func(name: string) -> u64;
  tf-call: func(handle: u64, args: string) -> u64;
  tf-stringify: func(handle: u64) -> string;
  tf-root-handle: func() -> u64;
  tf-root-get-path: func(root: u64, path: string) -> u64;
  tf-root-set-path: func(root: u64, path: string, val: string) -> result<_, string>;
  tf-root-json: func(root: u64, path: string) -> string;      // 批量：整段 JSON
  tf-root-i64: func(root: u64, path: string) -> list<s64>;    // 批量：整数列表
  tf-drop: func(handle: u64);
}

world template        { import env; export render: func(root: u64) -> string; }
world template-noarg  { import env; export render: func() -> string; }
world template-stdout { import env; import wasi:cli/stdout@0.2.12;
                        import wasi:io/streams@0.2.12;
                        export render: func(root: u64) -> string; }
world template-batch  { import env; export render: func(root: u64) -> string;
                        export render-i64: func(root: u64) -> string; }
```

`tf-root-json` / `tf-root-i64` 与 core 形态的 `tf_root_json` / `tf_root_i64` 语义一致
（见上文「批量取数」）：一次调用拿整段，取代逐项 `tf-root-get-path` + `tf-stringify`。
组件形态没有 `tf-last-error`，取不到时分别返回**空串** / **空列表**。
fixture：`testdata/wwwroot/wazy/template-batch.wat`（`render` 返回 JSON，
`render-i64` 返回 `list<s64>` 的原始字节），对应 `Test_component_Batch`。

宿主侧：

```go
w := &vweb_dynamic.Wazy{
	RootAsFirstArg: true,
	ComponentStdout: os.Stdout,            // 组件里的 wasi:cli/stdout 落到这里
	ComponentEnv: []string{"APP=1"},       // wasi:cli/environment
	ComponentArgs: []string{"--verbose"},  // argv（不含 argv[0]）
	ComponentInitialCWD: "/",              // wasi:cli/environment 的 initial-cwd
}
w.SetPath("./wwwroot/", "render.wasm")
w.ParseFile("./wwwroot/render.wasm")

exports, _ := w.ComponentInstanceExports(context.Background()) // 例：["render"]
w.Execute("render", &out, dot)                                 // 入口名默认 "render"
```

需要逃逸到 `waziwasi.WASIConfig` 的其余字段时（`HTTPClient`、`WallClock`、
`Dialer`/`ResolveIP`/`Listen`/`ListenPacket` 等）用钩子，钩子在默认值生成之后调用：

```go
w.ComponentWASITweak = func(cfg *waziwasi.WASIConfig) {
	cfg.WallClock = func() time.Time { return fixedTime } // 模板里时间可复现
}
```

网络（`AllowTCP`/`AllowUDP`）另有专门开关，默认 `Auto` = 按页面名约定：
`SetPath` 的 page 里带 `sandboxie` 的页面禁止真实网络，其余放行。

```go
w.ComponentNetwork = vweb_dynamic.ComponentNetworkDeny  // 一律不联网
w.ComponentNetwork = vweb_dynamic.ComponentNetworkAllow // 沙箱页也联网（自负风险）
```

`ComponentWASITweak` 在网络策略之后执行，仍可逐个覆盖 `AllowTCP`/`AllowUDP`。
放行意味着没有地址白名单（DNS + 任意地址），需要限制时在钩子里注入 `Dialer` 等。
禁止时 `wasi:http/outgoing-handler` 也会被拦（宿主注入拒绝出网的 `HTTPClient`），
只有 `ExecuteHTTP` 驱动的 incoming-handler 还能工作。

把组件当 `net/http.Handler` 用（guest 导出 `wasi:http/incoming-handler`）：

```go
w.ComponentHTTP = true                    // 必须开
w.ComponentMaxResponseBytes = 8 << 20     // 响应体上限 8MiB（0 = 不限）

http.Handle("/", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
	if err := w.ExecuteHTTP(rw, r); err != nil {
		http.Error(rw, err.Error(), http.StatusBadGateway)
	}
}))
```

`ExecuteHTTP` 的三个前置错误都在写响应之前返回（未 Parse / core module /
未开 `ComponentHTTP`），之后的 guest 执行失败由 wazy 就地写 500。

- 入口名写错时错误里会带可用导出列表（接口导出写成 `iface@version#member`）。
- `template` / `template-noarg` 的参数个数差异会自动兼容一次（只在「参数不匹配」时重试）。
- 组件里**不能有裸 `env` 导入**：`wasm-tools component new` 会拒绝。所以 `tf_*` 必须是
  WIT 接口（本仓库的 `wit/`）。

## guest 构建

### TinyGo：wasip1（只导入 preview1）

```bash
tinygo build -o render.wasm -target=wasip1 -buildmode=c-shared guest.go
```

### TinyGo：wasip2 的 core module（导入 `wasi:*@0.2.12`）

`-target=wasip2` 默认会调用 `wasm-tools component new` 生成**组件**，而组件不允许裸
`env` 导入。想让 TinyGo 停在 core module 阶段：复制 target JSON 并去掉 `wit-package` /
`wit-world` 两个字段，再指定这份 JSON：

```bash
tinygo build -o render.wasm -target=/path/to/wasip2-core.json guest.go
```

依赖：Binaryen 的 `wasm-opt`（`WASMOPT` 环境变量）+ `wasm-tools`（wasip2 需要）。

### 组件：TinyGo（Go 源码 + 手写 Canonical ABI）

`testdata/wwwroot/wazy/http-incoming.wasm`（`ExecuteHTTP` 的 fixture）就是这条路：
TinyGo 没有 wit-bindgen 生成的绑定，guest 直接按 Canonical ABI 写
`//go:wasmimport` / `//go:wasmexport`（名字里可以带 `@` `#` `[` `]`），再用
`-wit-package/-wit-world` 指定自己的 WIT 世界：

```bash
tinygo build -target=wasip2 -no-debug -wit-package wit -wit-world handler \
    -o ../http-incoming.wasm .
```

细节（`result`/`option` 的 join 宽度、什么时候用 retptr、`cabi_realloc` 由 TinyGo
运行时提供）写在 `testdata/wwwroot/wazy/http-incoming/readme.md` 里。

### 组件：WAT + wasm-tools（仓库里的 fixture 做法）

```bash
wasm-tools component embed wit -w template testdata/wwwroot/wazy/template.wat -o embedded.wasm
wasm-tools component new embedded.wasm -o testdata/wwwroot/wazy/template.wasm
```

- `wit/deps/` 里 vendored 了 WASI 0.2.12 的 WIT 包，所以离线可重建；
- WIT 里的 `wasi:*@0.2.12` 与 deps 必须**精确一致**（`component embed` 不接受更低版本）；
- 运行时（wazy 的组件 WASI 注册的是 `@0.2.3`）按语义化版本兼容，实测无需 `--import-name`。

仓库里现成的 fixture：

| 文件 | 形态 | 用途 |
|---|---|---|
| `testdata/wwwroot/wazy/render.wasm` | core（wasip1） | 真实 TinyGo guest，`tf_root_*` e2e |
| `testdata/wwwroot/wazy/render_wasip2.wasm` | core（wasip2） | 验证移植的 WASIp2 host |
| `testdata/wwwroot/wazy/template.wasm` | component | 最小组件：`render(root) -> Title` |
| `testdata/wwwroot/wazy/template-stdout.wasm` | component | 写真实 stdout（`wasi:cli/stdout` + `wasi:io/streams`） |
| `testdata/wwwroot/wazy/template-batch.wasm` | component | 批量取数：`tf-root-json` / `tf-root-i64`（`Test_component_Batch`） |
| `testdata/wwwroot/wazy/http-incoming.wasm` | component | Go/TinyGo 写的 `wasi:http/incoming-handler`（回 `method` + `path-with-query`），供 `ExecuteHTTP` |

## 沙箱与调优

```go
w := &vweb_dynamic.Wazy{
	MemoryLimitPages:      64,   // 每个内存实例最大 4MiB（0 = 默认 4GiB）
	TableLimitElements:    1024, // 表元素上限（仅 Wazy）
	MemoryCapacityFromMax: true, // 必须同时给 MemoryLimitPages，否则 parse 拒绝（防 4GiB 预分配）
	CoreFeatures:          api.CoreFeaturesV3, // 仅 Wazy：开 Wasm 3.0
	Interpreter:           false,              // true 强制解释器引擎
	ReadOnlyCache:         true,               // 仅 Wazy：只读编译缓存目录
	CloseOnContextDone:    true,               // 仅 Wazy：ctx 取消即关闭实例
	ReuseInstances:        true,               // 复用模块实例池（固定开销 ÷2，见下）
	MaxIdleInstances:      8,                  // 池里保留的空闲实例数（0 = 默认 8）
}

z := &vweb_dynamic.Wazero{
	CloseOnContextDone: false, // 默认：不为每次调用装 ctx 监听（快 10 倍，见下）
	ReuseInstances:     true,  // 默认关闭；打开后固定开销 427 µs → 115 µs
}
```

- 编译缓存目录：`<rootPath>/.cache`（wazero / wazy 各占一个子目录，互不干扰）。
- **取消语义**：`Wazero` 默认只在进入 `ExecuteContext` 时检查一次 ctx；要能掐死运行中的
  guest（含死循环）必须打开 `CloseOnContextDone`——它会为每次调用装一个监听 goroutine，
  实测空入口 97 µs → 1046 µs。`Wazy` 的引擎本身可中断，不需要这个开关。
- **实例复用**：`ReuseInstances` 让每次 `Execute` 复用「已跑过 `_initialize`」的模块实例，
  省掉每请求的实例化与 512 KiB 线性内存（实测 427 µs → 115 µs）；代价是 guest 的
  包级变量与堆跨请求保留——页面必须是「点对象的纯函数」。`Parse` / `Close` 会销毁整池。
  组件形态（component）不走实例池。
- FS 挂载：core 形态把 `rootPath` 挂到 guest 的 `/`；组件形态用 `ComponentFS`，
  未设置时同样挂 `rootPath`。
- `ComponentHTTP: true` 才会启用 `wasi:http`：
  guest 导入 `wasi:http/outgoing-handler` 时由 `Execute` 驱动；
  guest 导出 `wasi:http/incoming-handler` 时用 `ExecuteHTTP`（= `http.Handler`）。
- `ComponentInitialCWD` 只是 initial-cwd 标签，不授权访问；相对路径能否打开仍看挂载。
- 组件形态的其余 WASI 细节走 `ComponentWASITweak`（见上文示例）。
- 性能调优（批量取数、扁平参数、实例复用上限）见 [wasm-performance.md](wasm-performance.md)。

## 后端怎么选

| 需求 | 建议 |
|---|---|
| 只需要跑 core module | 两个都行；`Wazy` 覆盖面更广（component + 更多调优项） |
| 需要跑真正的组件（`wasm32-wasip2` 产物、`wasi:cli/run`） | 只能用 `Wazy` |
| 想对比编译器/解释器引擎性能 | 两个都有 `Interpreter` 开关 |
| 已有 wazero 生态/工具链 | `Wazero` |
