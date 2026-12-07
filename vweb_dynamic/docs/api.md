# 导出 API 一览

> 只列导出标识符。签名以源码/`pkg.go.dev` 为准，本文补充**可见行为**。

## 包级

```go
// 模板函数表（全局）。模板里直接用名字调用；Go 页面里 import "this" 后调用；
// WASM 里通过 tf_lookup / tf_call 调用。
var TemplateFunc template.FuncMap

// 注册一个「包」（本质是往 TemplateFunc 里批量加函数，按键名覆盖）。
func ExtendPackage(name string, deputy template.FuncMap)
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
| `Close() error` | — | ✅ | ✅ | ✅ | ✅ | ✅ |

`Template` 没有 `Close`：它只持有 `*template.Template`，没有外部资源。

通用行为：

- `out == nil` → 错误；`ctx` 已取消 → 直接返回 `ctx.Err()`。
- `in[0]` 若实现 `vweb.DotContexter`，`Execute` 会从中取 `ctx` 再调 `ExecuteContext`。
- `Execute` 的 `name` 语义**各引擎不同**，见 [engines.md](engines.md)。

## Template

```go
type Template struct{ /* 未导出字段 */ }

func (T *Template) SetPath(root, page string)
func (T *Template) Parse(r io.Reader) error
func (T *Template) ParseText(name, content string) error
func (T *Template) ParseFile(path string) error
func (T *Template) Execute(name string, out io.Writer, in ...any) error
func (T *Template) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
```

- `Execute` 忽略 `name`，执行解析时的整份模板。
- `ParseText` 的 `name` 就是模板名；`ParseFile` 用文件名的 base。

```go
// TemplateExtend 通过 ctx（key "Template"）注入给页面代码，
// 用于「用模板定义函数」。
type TemplateExtend struct{ *template.Template }

func (T *TemplateExtend) NewFunc(name string) (f func([]reflect.Value) []reflect.Value, err error)
func (T *TemplateExtend) Call(f func([]reflect.Value) []reflect.Value, args ...any) []any
func (T *TemplateExtend) ExecuteTemplate(out io.Writer, name string, in any) error
```

```go
// TemplateHeader 是文件头 // key=value 的解析结果；一般由 Parse 内部使用。
type TemplateHeader struct {
	EntryName             string
	File                  []string
	DelimLeft, DelimRight string
}

func (T *TemplateHeader) OpenFile(rootPath, pagePath string) (map[string]string, error)
```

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
func (T *Yaegi2) Close() error

// AOTFallback 返回因副本过期而退回默认模式的包（包名 -> 原因）。
func (T *Yaegi2) AOTFallback() map[string]string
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

	// 组件形态的 WASI 通道
	ComponentStdout io.Writer
	ComponentStderr io.Writer
	ComponentStdin  io.Reader
	ComponentEnv    []string
	ComponentArgs   []string
	ComponentFS     wazy.FSConfig
	ComponentHTTP   bool
}

func (T *Wazy) SetPath(root, page string)
func (T *Wazy) Parse(r io.Reader) error
func (T *Wazy) ParseText(name, content string) error
func (T *Wazy) ParseFile(p string) error
func (T *Wazy) Execute(name string, out io.Writer, in ...any) error
func (T *Wazy) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
func (T *Wazy) Close() error

// ComponentInstanceExports 实例化一次组件并返回全部导出名（排序去重）。
// 注意：会执行 guest 的初始化代码，仅建议调试/工具使用。
func (T *Wazy) ComponentInstanceExports(ctx context.Context) ([]string, error)
```

- 组件默认入口名是 `render`；入口名写错时错误里带可用导出列表。
- `ComponentFS` 为 nil 时，若 `rootPath` 非空则挂载到 guest 的 `/`。

## 错误

| 错误 | 触发 |
|---|---|
| `out writer is nil` | `Execute*` 传了 `nil` writer |
| `the template has not been parsed yet` | 未 `Parse` 或已 `Close` 就 `Execute` |
| `wazero 不支持 WebAssembly 组件模型（component）…` | `Wazero.Parse*` 收到 component |
| `module closed by proc_exit during _initialize/_start …` | WASM 的 `_start` 里 `proc_exit(0)` 关闭了模块 |
| `component 没有导出入口 %q；可用导出：…` | 组件入口名不存在 |
| `*Yaegi2CheckError` / `*Yaegi2OptionError` | 安全模式的选项不安全 |
| `vm.ErrBudget` / `vm.ErrCanceled` / `vm.ErrClosed` | Yaegi2 页面上限、取消、关闭 |
