# 导出 API 一览

> 只列导出标识符；个别必须说明的未导出细节（如注入用 key）会特别标注。签名以源码为准，
> 本文补充**可见行为**。

## 包级

```go
// 模板函数表（全局）。模板里直接用名字调用；Go 页面里 import "this" 后调用；
// WASM 里通过 tf_lookup / tf_call 调用。
// 类型是 map[string]any，与 text/template.FuncMap 底层一致，两边可直接赋值/转换。
// 函数签名不做过滤：0 个返回值、1 个、任意多个都可以（多返回值用 {{$a, $b := F}} 接）。
var TemplateFunc map[string]any

// 注册一个「包」（本质是往 TemplateFunc 里批量加函数，按键名覆盖）。
// deputy 可以直接传 text/template.FuncMap。
func ExtendPackage(name string, deputy map[string]any)
```

`errTemplateNotParse`（未 Parse 就 `Execute`）是内部错误，文本为
`the template has not been parsed yet`。

## 公共方法形状

| 方法 | Template | Ixgo | Yaegi | Yaegi2 | Wazero | Wazy |
|---|---|---|---|---|---|---|
| `SetPath(root, page string)` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `Parse(r io.Reader) error` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `ParseText(name, content string) error` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `ParseFile(path string) error` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `Execute(name string, out io.Writer, in ...any) error` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| `Close() error` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |

## Template

```go
type Template struct{ /* 未导出字段 */ }

func (T *Template) SetPath(root, page string)
func (T *Template) Parse(r io.Reader) error
func (T *Template) ParseText(name, content string) error
func (T *Template) ParseFile(path string) error
func (T *Template) Execute(entryName string, out io.Writer, in ...any) error
func (T *Template) ExecuteContext(ctx context.Context, entryName string, out io.Writer, in ...any) error
func (T *Template) Close() error
```

- `Execute` 忽略 `entryName`，执行解析时的整份模板。
- `ParseText` 的 `name` 就是模板名；`ParseFile` 用文件名的 base。
- **模板点 = `Execute` 的可变参数组成的 `[]any`**：单参数用 `{{.}}`，多参数用 `{{index . 0}}`。
- 并发：`Parse*` / `SetPath` 是写操作，期间不要并发 `Execute`；解析完成后多 goroutine
  并发 `Execute` 安全。

### 引擎

`internal/template`（`text/template` 的分支）。在标准语法之上：

| 扩展 | 写法 | 说明 |
|---|---|---|
| 多返回值 | `{{$a, $b := F}}`、`{{$a, $b = F}}` | 函数/方法可返回任意个值，按位置赋给多个变量；尾部 `error` 非 nil 时照旧中止执行 |
| `{{loose}}` | 放在模板里 | 返回的 error 不中止执行（作为最后一个值交给模板）；单值处遇到多值取第一个；声明变量数不严格校验 |
| `{{return}}` | 放在模板里 | 结束**当前模板**的执行：被 `{{template}}` 调用时返回调用方，最外层则结束整个执行 |

- 函数签名**不再过滤**：0 返回值（`Register`/`Delete`/`Send`…）、`(T, bool)`（`Recv`/`TryRecv`）
  都能用；把多返回值写在单值处（如 `{{Recv .}}`）报
  `multiple-value in single-value context`。
- 解析期**不校验**函数是否已定义（`SkipFuncCheck`）：模板可以先引用，执行前再补上
  （见 `Register`）；始终没定义时在执行期报 `"nope" is not a defined function`，而不是解析期。

### 运行期定义函数（`TemplateExtend`）

`Execute` 会把一个 `*TemplateExtend` 注入 `in[0]`（`vweb.DotContexter`）的 ctx。
注入用的 key 是内部常量 `templateContextKey`，值就是字符串 `"Template"`（模板只能传字符串）：

```tmpl
{{$t := .Context.Value "Template"}}
```
```go
te, _ := ctx.Value("Template").(*vweb_dynamic.TemplateExtend) // ctx 来自 dot
```

> 包内另有**未导出**的便利函数 `templateFrom(ctx) *TemplateExtend`（省掉类型断言）；
> 外部代码请用上面的字符串取值。

```go
type TemplateExtend struct{ /* 未导出字段 */ }

func (T *TemplateExtend) Defined(name string) bool
func (T *TemplateExtend) Execute(name string, out io.Writer, in any) error
func (T *TemplateExtend) Func(name string) (TemplateCall, error)
func (T *TemplateExtend) Register(name string) error

// TemplateCall 由模板定义出来的函数，可以直接在 Go 里调用。
type TemplateCall func(args ...any) ([]any, error)
```

| 方法 | 作用 |
|---|---|
| `Defined(name)` | 该名字的模板是否已定义 |
| `Execute(name, out, in)` | 执行名为 `name` 的模板并写入 `out`（会顺带给 `in` 注入扩展句柄） |
| `Func(name)` | 把模板包装成 Go 函数；模板未定义时返回 `template "x" not defined` |
| `Register(name)` | 把模板注册成**同名模板函数**，之后模板里可直接写 `{{name .}}` |

`Func` 返回的是普通 Go 函数值：Go 里直接 `f(args...)`，模板里要用 `call`：
`{{$out := call $f "Tom"}}`（它的 error 结果在 nil 时会被引擎丢掉，所以只接一个变量；
想同时接 error 就写 `{{loose}}`）。

模板函数（`Func` 的返回值、以及 `Register` 后的调用）遵循同一套约定：

| 情形 | 结果 |
|---|---|
| 模板没调用过 `.Result` | 渲染出的文本作为唯一返回值 |
| 模板调用了 `.Result` | 返回它写入的值 |
| `.Result` 的**最后一个值**是 `error` 且非 nil | 作为调用错误返回，其它返回值被忽略 |

`Register` 之后从模板里调用（`{{name .}}`）时再压一层：一个返回值原样、多个返回值给
`[]any`、没有返回值给 `nil`。

模板函数的点（dot）是 `*FuncArgs`：

```go
type FuncArgs struct{ /* 未导出字段 */ }

func (T *FuncArgs) Arg(i int) (any, error) // 0 基；越界报 "arg N out of range: …"
func (T *FuncArgs) Args() []any
func (T *FuncArgs) NArg() int
func (T *FuncArgs) Result(out ...any)      // 追加返回值；传单个 []any 时展开
```

```tmpl
{{define "greet"}}Hi {{.Arg 0}}{{end}}                          {{/* 渲染文本即返回值 */}}
{{define "add"}}{{.Result (Compute (.Arg 0) "+" (.Arg 1))}}{{end}} {{/* → [3] */}}
{{define "id"}}{{.Result .Args}}{{end}}                         {{/* 参数原样返回 */}}
```

> `Register` 能生效依赖上面「解析期不校验函数」这条：`{{greet "Tom"}}` 解析时放过、
> 执行到它之前由 `Register` 补上。注册会覆盖同名函数（含 `TemplateFunc` 里的内置函数）。

## Ixgo

```go
type Ixgo struct {
	// 单个已解析页面同时执行的入口函数上限（每个快照的 Interp 池）。
	// <=0 时取 GOMAXPROCS 并夹在 2..16。
	MaxConcurrency int
}

func (T *Ixgo) SetPath(root, page string)
func (T *Ixgo) Parse(r io.Reader) error
func (T *Ixgo) ParseText(name, content string) error
func (T *Ixgo) ParseFile(path string) error
func (T *Ixgo) Execute(name string, out io.Writer, in ...any) error
func (T *Ixgo) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
func (T *Ixgo) Close() error
```

## Yaegi

```go
type Yaegi struct{ /* 未导出字段 */ }

func (T *Yaegi) SetPath(root, page string)
func (T *Yaegi) Parse(r io.Reader) error
func (T *Yaegi) ParseText(name, content string) error
func (T *Yaegi) ParseFile(p string) error
func (T *Yaegi) Execute(name string, out io.Writer, in ...any) error
func (T *Yaegi) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
func (T *Yaegi) Close() error
```

## Yaegi2

```go
type Yaegi2 struct {
	// nil = 完全信任模式；非 nil = 安全模式（零值即安全默认）。
	Host *Yaegi2Host

	// 用原生符号表提供第三方包（自动注册 + 生成声明桩 + ModeNative）。
	Native []*Yaegi2Native

	// 逐 import path 覆盖载入模式（优先级最高）。
	Modes map[string]vm.Mode
}

func (T *Yaegi2) SetPath(root, page string)
func (T *Yaegi2) Parse(r io.Reader) error
func (T *Yaegi2) ParseText(name, content string) error
func (T *Yaegi2) ParseFile(p string) error
func (T *Yaegi2) Execute(entryName string, out io.Writer, in ...any) error
func (T *Yaegi2) ExecuteContext(ctx context.Context, entryName string, out io.Writer, in ...any) error
func (T *Yaegi2) AOTFallback() map[string]string // 本次 Parse 里「AOT 副本被放弃、改解释执行」的包与原因
func (T *Yaegi2) Close() error
```

> `Host` / `Native` / `Modes` 应在 `Parse` 之前设置，`Parse` 期间不要并发修改。

```go
// Yaegi2Host 安全模式配置；零值即可用（全部取安全默认）。
type Yaegi2Host struct {
	Env          []string              // 页面可见的环境变量（"k=v"）；nil = 一个都不给
	UseUnsafe    bool                  // 允许 import unsafe / syscall（只读子集）
	Mounts       []vm.Mount            // 限制页面能按路径访问的目录
	Stdout       io.Writer             // 接管页面 os.Stdout
	Stderr       io.Writer             // 接管页面 os.Stderr
	GoPanic      func(r any)           // 接收后台 goroutine 的 panic
	OnMissingEnv func(name string)     // 页面读了没给的环境变量时回调
	Options      func(opts *vm.Options) // 在安全默认之上做最后修改
}
```

```go
// Yaegi2Native 声明一个用原生符号表提供的包。
type Yaegi2Native struct {
	Name  string      // import path
	Table *vm.Package // 符号表
}

// Yaegi2NativeFromExports 把 map[包路径]map[函数名]reflect.Value 转成 Native 列表。
func Yaegi2NativeFromExports(exports map[string]map[string]reflect.Value) []*Yaegi2Native
```

安全模式配套：

```go
func Yaegi2HostOptions() vm.Options                                   // 安全默认值
func Yaegi2CheckOptions(o vm.Options) error                            // 载入前校验
func Yaegi2HostEnv() []string                                          // 宿主全部环境变量
func Yaegi2EnvFilter(names, prefixes []string) []string                // 只放行指定变量
func Yaegi2AOTCopies() []string                                        // 已注册的 AOT 副本
func Yaegi2AOTGoVersions() []string                                    // 副本的 Go 版本

type Yaegi2CheckError struct{ Problems []*Yaegi2OptionError }          // Unwrap() []error
type Yaegi2OptionError struct {                                       // 单个被拒绝的选项
	Option string // "Budget" / "Sandbox.Budget" / `Modes["fmt"]` …
	Reason string
	Err    error
}
```

## Wazero

```go
type Wazero struct {
	RootAsFirstArg bool // in[0] 只当 root（true）或同时传给入口（false）
	Interpreter    bool // 强制解释器引擎
	CloseOnContextDone bool // ctx 结束即中断 guest（默认 false，见下）
	ReuseInstances     bool // 复用模块实例池（默认 false）
	MaxIdleInstances   int  // 池里保留的空闲实例数（0 = 默认 8）
	MemoryLimitPages     uint32 // 每个内存实例的最大页数（0 = 默认 4GiB）
	MemoryCapacityFromMax bool  // 按声明的 max 预分配（必须同时给 MemoryLimitPages）
}

func (T *Wazero) SetPath(root, page string)
func (T *Wazero) Parse(r io.Reader) error
func (T *Wazero) ParseText(name, content string) error
func (T *Wazero) ParseFile(p string) error
func (T *Wazero) Execute(name string, out io.Writer, in ...any) error
func (T *Wazero) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
func (T *Wazero) Close() error
```

- 遇到 component 二进制：`Parse` 返回「wazero 不支持组件模型」的明确错误。
- `MemoryCapacityFromMax` 与 `MemoryLimitPages` 同时为零值时 `Parse` 会拒绝（防 4GiB 预分配）。
- `CloseOnContextDone` 默认 **false**：wazero 的 `WithCloseOnContextDone` 会在**每次
  guest 调用**上额外起一个监听 goroutine（实测空入口 97 µs → 1046 µs）。关闭后 ctx 只在
  进入 `ExecuteContext` 时检查一次；要能掐死运行中的死循环就打开它，或改用 `Wazy`
  （引擎本身可中断，每次调用 ~60 µs）。详见 [wasm-performance.md](wasm-performance.md)。
- `ReuseInstances` 默认 **false**：打开后每次 `Execute` 从池里取「已跑过 `_initialize`、
  带 witgo host」的实例，固定开销 427 µs → 115 µs、内存 512 KiB → 13 KiB/次。
  宿主侧状态（`tf_*` 句柄、root、错误槽）每请求清理，**guest 自己的包级变量与堆会跨请求
  保留**，因此页面必须渲染成「点对象的纯函数」。`Parse`/`Close` 会销毁整池。

## Wazy

```go
type Wazy struct {
	// core / component 共用
	RootAsFirstArg bool
	Interpreter    bool
	CloseOnContextDone bool   // ctx 取消即关闭当前实例（对齐 wazero 语义）

	// 沙箱 / 调优
	MemoryLimitPages      uint32
	TableLimitElements    uint32
	MemoryCapacityFromMax bool
	CoreFeatures          api.CoreFeatures // 0 = V2；可设 V3
	ReadOnlyCache         bool             // 只读编译缓存目录
	ReuseInstances        bool             // 复用模块实例池（同 Wazero，组件形态不生效）
	MaxIdleInstances      int              // 池里保留的空闲实例数（0 = 默认 8）

	// 组件形态的 WASI 通道
	ComponentStdout io.Writer
	ComponentStderr io.Writer
	ComponentStdin  io.Reader
	ComponentEnv    []string
	ComponentArgs   []string
	ComponentFS     wazy.FSConfig
	ComponentHTTP   bool

	// 组件形态的 wasi:sockets（TCP/UDP）策略：零值 Auto 按页面名约定
	// （pagePath 带 sandboxie 的页面禁止真实网络，其余放行）；
	// ComponentNetworkAllow / ComponentNetworkDeny 强制覆盖。
	ComponentNetwork ComponentNetworkMode

	// 组件形态的 WASI 细项（对应 waziwasi.WASIConfig.InitialCWD / MaxResponseBytes）
	ComponentInitialCWD       string
	ComponentMaxResponseBytes int64

	// ComponentWASITweak 在默认配置生成后调用，可覆盖任意 WASIConfig 字段
	// （AllowTCP/AllowUDP、HTTPClient、WallClock、Dialer 等）。每次 Execute 调用一次。
	ComponentWASITweak func(cfg *waziwasi.WASIConfig)
}

func (T *Wazy) SetPath(root, page string)
func (T *Wazy) Parse(r io.Reader) error
func (T *Wazy) ParseText(name, content string) error
func (T *Wazy) ParseFile(p string) error
func (T *Wazy) Execute(name string, out io.Writer, in ...any) error
func (T *Wazy) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
func (T *Wazy) ExecuteHTTP(w http.ResponseWriter, r *http.Request) error
func (T *Wazy) Close() error

// ComponentInstanceExports 实例化一次组件并返回全部导出名（排序去重）。
// 注意：会执行 guest 的初始化代码，仅建议调试/工具使用。
func (T *Wazy) ComponentInstanceExports(ctx context.Context) ([]string, error)
```

- 组件默认入口名是 `render`；入口名写错时错误里带可用导出列表。
- `ComponentFS` 为 nil 时，若 `rootPath` 非空则挂载到 guest 的 `/`。
- `ComponentHTTP` 只覆盖两条路：guest **导入** `wasi:http/outgoing-handler`
  时由 `Execute` 驱动；guest **导出** `wasi:http/incoming-handler` 时由
  `ExecuteHTTP` 驱动（当成 `http.Handler` 用，每次调用一个独立实例）。
- `ComponentMaxResponseBytes` 是护栏：wazy 会把整个响应体缓冲在宿主内存里，
  0 表示不限。
- 其余 WASI 细节（`HTTPClient`/`WallClock`/`Dialer`/`ResolveIP`/`Listen`…）
  走 `ComponentWASITweak`，本包不逐个做成字段：这些多是测试注入口。
- 网络（`AllowTCP`/`AllowUDP`）由 `ComponentNetwork` 统一决定，它排在
  `ComponentWASITweak` 之前，所以钩子仍可覆盖：

  | 取值 | 行为 |
  |---|---|
  | `ComponentNetworkAuto`（零值） | `SetPath` 的 page 里带 `sandboxie`（不区分大小写，目录名/文件名均可）的页面禁止，其余放行 |
  | `ComponentNetworkAllow` | 无条件放行 TCP/UDP |
  | `ComponentNetworkDeny` | 无条件禁止：`wasi:sockets` 不注册，guest 调用即 trap |

  「放行」没有地址白名单：guest 可做 DNS 并直连任意地址（含内网与云元数据），
  只应在信任 guest 时使用；需要地址级限制时用 `ComponentWASITweak` 注入
  `Dialer`/`ResolveIP`/`Listen`/`ListenPacket`。该策略只作用于**组件**形态，
  core module（`wazy.go`/`wazero.go` 的 `wasip2` host）一直是注册 `wasi:sockets` 的。
- 「禁止」时不仅 `AllowTCP`/`AllowUDP` 关闭，`ComponentHTTP` 下
  `wasi:http/outgoing-handler` 也会被拦（宿主注入拒绝出网的 `HTTPClient`，
  错误为 `errComponentNetworkDenied`）；`ExecuteHTTP`（incoming）不受影响。

## 错误

| 错误 | 触发 |
|---|---|
| `out writer is nil` | `Execute*` 传了 `nil` writer |
| `the template has not been parsed yet` | 未 `Parse` 或已 `Close` 就 `Execute` |
| `template "x" not defined` | `TemplateExtend.Func / Register / Execute` 指定的模板没定义 |
| `"x" is not a defined function` | `Template` 页面上调用了不存在的函数（执行期，不是解析期） |
| `multiple-value in single-value context` | 多返回值用在了只收一个值的地方（打印、管道中段、`if`/`range`、实参） |
| `assignment mismatch: N variables but … returns M values` | `{{$a, $b := F}}` 的变量个数与返回值不符（`{{loose}}` 下允许多余的被丢弃） |
| `arg N out of range: the template was called with M argument(s)` | 模板函数里 `.Arg N` 越界 |
| `ErrPageGoroutine`（`errors.Is`） | `Ixgo.Parse*` 在页面源码里发现 `go` 语句，且 `GoroutinePolicy` 为 `GoroutineReject`（零值） |
| `wazero 不支持 WebAssembly 组件模型（component）…` | `Wazero.Parse*` 收到 component |
| `module closed by proc_exit during _initialize/_start …` | WASM 的 `_start` 里 `proc_exit(0)` 关闭了模块 |
| `component 没有导出入口 %q；可用导出：…` | 组件入口名不存在 |
| `*Yaegi2CheckError` / `*Yaegi2OptionError` | 安全模式的选项不安全 |
| `vm.ErrBudget` / `vm.ErrCanceled` / `vm.ErrClosed` | Yaegi2 页面上限、取消、关闭 |
