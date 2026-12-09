# 引擎详解

六个引擎的公共接口完全一致（见 [api.md](api.md)），差异在「页面是什么、入口怎么找、
返回值怎么变输出、能不能沙箱」。下面逐个说明**可见行为**。

## 目录

- [Template](#template)
- [Ixgo](#ixgo)
- [Yaegi](#yaegi)
- [Yaegi2](#yaegi2)
- [Wazero / Wazy](#wazero--wazy)
- [横向对照](#横向对照)

---

## Template

**页面 = 模板文本**（内置引擎 `internal/template`，是 `text/template` 的分支），额外支持
「语法块」写法，以及下面这些标准库没有的扩展：

| 扩展 | 写法 | 说明 |
|---|---|---|
| 多返回值 | `{{$a, $b := F}}`、`{{$a, $b = F}}` | 函数/方法可返回任意个值，按位置赋给多个变量；`(T, error)` 时非 nil 错误照旧中止执行 |
| `{{loose}}` | 放在模板里 | 返回的 error 不再中止执行（作为最后一个值交给模板）；单值处遇到多值取第一个；声明变量数不严格校验 |
| `{{return}}` | 放在模板里 | 结束**当前模板**的执行：被 `{{template}}` 调用时返回调用方，写在最外层则结束整个执行 |

```tmpl
{{$v, $err := .Lookup "key"}}          {{/* 取错误而不中止 */}}
{{$q, $r := divmod 7 3}}               {{/* 两个返回值 */}}
{{loose}}{{$v := .Lookup "key"}}       {{/* 错误被忽略，只取第一个值 */}}
{{range .Items}}{{.}}{{return}}{{end}} {{/* 提前结束本模板 */}}
```

```go
var tp vweb_dynamic.Template
tp.SetPath("./wwwroot/", "index.tmpl")
tp.ParseFile("./wwwroot/index.tmpl")
tp.Execute("", &out, dot) // 入口名参数被忽略
tp.Close()
```

### 语法块（`format`）

当某行**以分隔符结尾**（如 `{{`）时进入「语法模式」，后续行会被自动包上分隔符，直到遇到
**以右分隔符开头**的行。于是可以写成：

```tmpl
{{
if eq 1 1
}}
    yes
{{
end
}}
```

等价于 `{{if eq 1 1}}` / `{{end}}`。语法模式下：

- 空行与 `//` 开头的注释行被丢弃；
- 行首行尾的空白会被收紧；
- 文本模式下的行原样输出（保留换行）。

分隔符可用文件头改：`// delimLeft={%`、`// delimRight=%}`，默认 `{{` `}}`。

### 文件头与子模板

- `// file=./part.tmpl`：额外载入的模板文件（可多次），以**文件名**注册为子模板，
  可用 `{{template "part.tmpl" .}}` 调用。
- 路径最终都以 `SetPath` 的 `rootPath` 为根（不能越出根目录）。

### 入口与数据

- `Execute(name, ...)` 的 `name` **被忽略**：执行的是 `ParseText` 的 name / `ParseFile` 的
  文件名对应的模板。
- **模板点 = `Execute` 的可变参数组成的 `[]any`**。所以：
  - `Execute("", &out, dot, dot2)` → 多参数在模板里取它要写 `{{index . 0}}`；
  - `range .` 会遍历各个参数；`Len .` 得到参数个数。
  - `Execute("", &out, dot)` → 单参数模板里取它要写 `{{.}}`；

- `TemplateFunc` **整表注入，不再按签名过滤**：引擎接受 0 个返回值（`Register`/`Delete`/`Send`…）、
  1 个返回值，以及多返回值（`Recv`/`TryRecv` 的 `(T, bool)`）——多返回值用 `{{$a, $b := F}}` 接收，
  写在单值处（如 `{{Recv .}}`）会报 `multiple-value in single-value context`。

### 运行期定义函数（`TemplateExtend`）

`Execute` 会把一个 `*TemplateExtend` 注入 `in[0]` 的 `ctx`（key `TemplateContextKey`，值是字符串
`"Template"`，因为模板只能传字符串）。于是可以「用模板定义函数、再在 Go 里调用」：

```tmpl
{{define "greet"}}Hello {{.Arg 0}}{{end}}
{{define "add"}}{{.Result (Compute (.Arg 0) "+" (.Arg 1))}}{{end}}
```

```go
te, _ := ctx.Value("Template").(*vweb_dynamic.TemplateExtend) // ctx 来自 dot
f, err := te.Func("greet")                // 出错返回 error，不 panic
out, err := f("World")                    // out = ["Hello World"]

g, _ := te.Func("add")
sum, _ := g(1, 2)                         // 调用了 Result，返回它写入的值：[3]

// 也可以把模板注册回模板引擎，模板里直接按名字调用
err = te.Register("greet")                // 之后 {{greet "Tom"}}
```

`Register` 之所以能在运行期生效，是因为这个引擎**关掉了「函数必须已定义」的解析期校验**
（`SkipFuncCheck`）：`{{greet "Tom"}}` 解析时放过，执行前被 `Register` 补上；真的没定义时，
报错从解析期挪到执行期——`"nope" is not a defined function`。

模板函数的点（dot）是 `*FuncArgs`：

| 写法 | 含义 |
|---|---|
| `{{.Arg 0}}` | 第 0 个参数；越界直接报错（不再静默 nil / panic） |
| `{{.Args}}` | 全部参数（`[]any`） |
| `{{.NArg}}` | 参数个数 |
| `{{.Result v}}` | 追加一个返回值；**没有调用过 Result 时，渲染出的文本就是唯一返回值** |
| `{{.Result .Args}}` | 传单个 `[]any` 会展开，等价于「把参数原样返回」 |

`Result` 的**最后一个值**是 `error` 且非 nil 时，它就是调用错误（与模板函数的 `(T, error)`
约定一致），此时其它返回值被忽略；不是最后一个值时只是一个普通值：

```tmpl
{{define "check"}}{{.Result "ok" (Validate .)}}{{end}}   {{/* 校验失败 → f() 返回 error */}}
```

注意：

- 模板里拿到句柄需要能访问 dot 的 `Context`（dot 是 `*vweb.Dot`）：`{{$t := .Context.Value "Template"}}`；
  `Func` 返回的是函数值，模板里要用 `call` 调用：`{{$out := call $f "Tom"}}`（它的 error 结果
  为 nil 时会被引擎丢掉，所以只接一个变量；想同时接 error 就写 `{{loose}}`）。
- 不依赖这个能力时，Template 引擎上面的用法都可用。

### 模板函数

每次 `Parse` 都会把当时的 `TemplateFunc` **全量注入**——所以新增函数在下次 `Parse` 后生效。
运行期还可以用 `{{$t.Register "name"}}`（或 Go 侧 `te.Register`）补注册。

解析期**不校验**「函数是否已定义」（`SkipFuncCheck`）：模板里可以先引用、执行前再补上；
如果最终没定义，报错出现在**执行期**（`"nope" is not a defined function`），而不是解析期。
代价是函数名拼错不再在 `Parse` 阶段暴露。

### 并发

- `Parse` / `ParseFile` / `ParseText` / `SetPath` 写操作期间，不要并发 `Execute`。
- 解析完成后，多 goroutine 并发 `Execute` 是安全的（读锁 + 模板引擎本身支持）。

---

## Ixgo

**页面 = Go 源码**，由 `github.com/goplus/ixgo` 解释执行。

```go
var p vweb_dynamic.Ixgo
p.MaxConcurrency = 8          // 可选：每个快照的 Interp 池上限
p.SetPath("./wwwroot/igop", "pkg1.go")
p.ParseFile("./wwwroot/igop/pkg1.go")
p.Execute("", &out, 42)       // 入口由文件头 // entryName= 指定
p.Close()
```

页面示例（`pkg1.go`）：

```go
// entryName=abc
// file=y2.go
package main

import "a"    // 从 <rootPath>/src/a 载入

func abc(in any) string {
	if A() != "A" { // A() 来自 TemplateFunc（注册为 interpreter 外部函数）
		return "!A"
	}
	return a.Sprint(in)
}
```

要点：

- **模板函数直接按名字调用**（`ixgo.RegisterExternal`），不需要 `import "this"`。
- `import` 的包从 `<rootPath>/src/<import path>` 找（`SetPath` 的 root 就是 GoPath）。
- 入口：文件头 `entryName` 优先；否则把 `Execute`方法的参数 `entryName` 当函数调用入口。
- 返回值 → 输出：`string` / `[]byte` / `io.Reader` / `fmt.Stringer` / `nil`；
  其它类型会返回 `ixgo call %s returned unrecognized data type` 错误。
- **并发**：`SetPath` 与 `Execute` 可并发；`Parse*` 原子发布新快照（失败保留旧快照）；
  同一快照上的并发 `Execute` 各自借用一个独立 `ixgo.Interp`，超过 `MaxConcurrency`
  才排队。
- `MaxConcurrency <= 0` 时取 `GOMAXPROCS` 并夹在 2..16（池太大有耗尽 ixgo icall 槽位的
  风险，槽位耗尽时 ixgo 会 `log.Fatalf`）。
- 同一个 Interp 被复用时，页面**包级变量会跨请求保留**；不同 Interp 之间互不共享。
- **页面代码不要让 goroutine 逃逸出入口函数。** ixgo 把 `go` 语句编译成真正的 goroutine，
  而 `RunFunc` 不会等它结束：`Execute` 一返回 Interp 就归还池子，逃逸的 goroutine 会和
  下一个借到该 Interp 的请求并发读写同一份包级变量/函数表/icall 桩位。
  
---

## Yaegi

**页面 = Go 源码**，由 `github.com/traefik/yaegi`（v1）解释执行。

```go
var p vweb_dynamic.Yaegi
p.SetPath("./wwwroot", "yagei/y1.go")
p.ParseFile("./wwwroot/yagei/y1.go")
p.Execute("", &out, dot)
p.Close()
```

页面示例（`y1.go`）：

```go
// entryName=main
// file=/yagei/y2.go
package main

import (
	"fmt"
	"this" // 模板函数包
)

func main(a interface{}) string {
	if !this.IsNil(nil) {
		panic("error")
	}
	return fmt.Sprint(a)
}
```

要点：

- 模板函数通过 **`import "this"`** 调用（`this` 是内部注入的包，内容是 `TemplateFunc`）。
- 入口：文件头 `entryName` 优先；否则把 `Execute`方法的参数 `entryName` 当函数调用入口。
- 返回值 → 输出：`string` / `[]byte` / `io.Reader` / `fmt.Stringer` / `nil`；
  **最后一个返回值是 `error` 时优先处理**；无法识别的类型只记日志、不报错。
- 入口函数是惰性求值的（首次调用时 `Eval`，之后缓存）。
- **并发**：`Parse` / `Close` 期间不要并发 `Execute`；解析完成后并发 `Execute` 安全
  （快照通过 `atomic.Pointer` 持有）。
- 无沙箱：页面就是宿主进程内解释执行的 Go 代码。

---

## Yaegi2

**页面 = Go 包**，由 `github.com/traefik/yaegi/v2` 载入。为了让 v2 能按 GOPATH 模式载入，
本包会把页面**写到磁盘**再载入：

```
<GoPath>/src/vweb_dynamic/pages/<页面名>_<哈希>/   ← 你的页面源码（包名被改写为 page）
<GoPath>/src/vweb_dynamic/this/this.go           ← 自动生成的 this 声明桩
```

- `GoPath` 就是 `SetPath` 的 root；未设置时用进程临时目录（此时页面只能 import 标准库）。
- `<页面名>_<哈希>` 由页面路径稳定生成，不同页面不会互相覆盖。
- 同页面的并发 `Parse` 会用页面级互斥锁串行（写盘 + 载入）。

```go
var p vweb_dynamic.Yaegi2
p.Host = &vweb_dynamic.Yaegi2Host{} // 可选：安全模式（零值即安全默认）
p.SetPath("./wwwroot", "index.go")
if err := p.ParseFile("./wwwroot/index.go"); err != nil { ... }
p.Execute("Main", &out, dot)
p.Close()
```

页面示例：

```go
// entryName=Main
package main

import "this"

func Main(in any) string { return this.Str(in) }
```

要点：

- 模板函数：`import "this"`（声明桩自动生成，调用走宿主原生函数表）。
- 入口：文件头 `entryName` 优先；否则把 `Execute`方法的参数 `entryName` 当函数调用入口。
- 入口包装：页面里的函数会被自动包装导出（`VwebDynamicEntry*`），`Execute` 用页面函数名
  调用；入口名同样「文件头 `entryName` 优先」。
- 返回值 → 输出：`string` / `[]byte` / `io.Reader` / `fmt.Stringer`；`error` 优先；
  其它类型记日志不中断。
- **`ExecuteContext` 的取消**只有在安全模式且 `Host.Options` 打开了 `Cancel` 时才真正中断
  （返回 `vm.ErrCanceled`）；原生阻塞调用无法中断，但安全模式的 `Budget` 上限仍生效。

### 安全模式（`Yaegi2.Host`）

`Host == nil` 是完全信任模式（能力与 v1 一致）。设置 `Host` 后（零值即默认）：

- 不能 import `os/exec`、`plugin`、`net/http/cgi`、`go/build`、`go/importer`、
  `net/http/pprof`、`go/types`，以及标准库 `internal` 包；
- `import unsafe` / `syscall` 需要 `UseUnsafe`（`syscall` 只给只读子集）；
- `os.Exit`、`log.Fatal*` 变成 panic（可 recover），不再杀宿主；
- 页面有**自己的环境变量副本**（`Env`，默认一个都不给）；`os.Setenv` 只改自己副本；
- 资源上限：`Budget`/`BudgetRate`（CPU）、`MaxMemory`、`MaxGoroutines`、`MaxStack`、
  `LoadTimeout`（载入期）；`for {}` 以 `vm.ErrBudget` 结束；
- `Mounts` 限定页面能按路径访问的目录（越界返回 `fs.ErrPermission`）；
- `Stdout`/`Stderr` 接管页面的 `os.Stdout`/`os.Stderr`；
- `GoPanic` 接收页面后台 goroutine 的 panic；`OnMissingEnv` 提示"页面读了没给的环境变量"。

配套函数：

| 函数 | 作用 |
|---|---|
| `Yaegi2HostOptions() vm.Options` | 安全默认值 |
| `Yaegi2CheckOptions(o vm.Options) error` | 载入前校验（禁止 Unrestricted/RealProcess 等） |
| `Yaegi2HostEnv() []string` | 宿主全部环境变量（与 v1 一致的宽松用法） |
| `Yaegi2EnvFilter(names, prefixes []string) []string` | 只放行指定变量 |
| `Yaegi2AOTCopies() []string` | 宿主里已注册的 AOT 副本包列表 |
| `Yaegi2AOTGoVersions() []string` | 副本的 Go 版本（副本与宿主版本不符时会被 vm 退回） |
| `(*Yaegi2).AOTFallback() map[string]string` | 哪些包因副本过期退回了默认模式 |

错误类型：`*Yaegi2CheckError`（含多个原因，`Unwrap() []error`）、`*Yaegi2OptionError`。

### 载入模式

| 字段 | 作用 |
|---|---|
| `Host` | 安全模式（见上）；`nil` = 完全信任 |
| `Native []*Yaegi2Native` | 用原生符号表提供第三方包（自动注册符号表 + 生成声明桩 + `ModeNative`） |
| `Modes map[string]vm.Mode` | 逐 import path 覆盖载入模式（优先级最高） |

`Yaegi2NativeFromExports(map[string]map[string]reflect.Value) []*Yaegi2Native` 可以把
`*_lib` 这类符号表转成 `Native` 列表。

> **AOT 是自动的**：宿主注册了副本（`aotgen` 生成的包在 `init` 里 `vm.RegisterAOT`）时
> 自动启用；没有副本就自动关闭，标准库用真实实现。没有 `Yaegi2.AOT` 这样的开关字段。

---

## Wazero / Wazy

**页面 = WebAssembly**。详见 [wasm.md](wasm.md)，这里只列差异：

| 能力 | Wazero | Wazy |
|---|---|---|
| core module（wasip1 / wasip2-core） | ✅ | ✅ |
| component（组件模型） | ❌ `Parse` 直接报错 | ✅ 按 magic 自动分流 |
| `RootAsFirstArg` | ✅ | ✅ |
| `Interpreter`（强制解释器引擎） | ✅ | ✅ |
| 内存页上限 / 按 max 预分配 | ✅ | ✅ |
| 表元素上限 | ❌（wazero 无此 API） | ✅ |
| `CoreFeatures`（可开 Wasm 3.0） | ❌ | ✅ |
| 只读编译缓存 | ❌ | ✅ |
| `CloseOnContextDone`（取消即关闭） | 默认开启 | 可选开关 |
| 组件 stdio/env/args/FS/cwd | — | ✅ |
| 组件 WASI 逃生口（`ComponentWASITweak`） | — | ✅ |
| `ExecuteHTTP`（组件当 `http.Handler`） | — | ✅ |
| `ComponentInstanceExports(ctx)` | — | ✅ |

---

## 横向对照

| | Template | Ixgo | Yaegi | Yaegi2 | Wazero | Wazy |
|---|---|---|---|---|---|---|
| 页面格式 | 模板文本 | Go 源码 | Go 源码 | Go 包 | core WASM | core WASM / component |
| 模板函数入口 | 直接名字 | 直接名字 | `import "this"` | `import "this"` | `tf_*` 桥 | `tf_*` 桥 / WIT |
| 入口名来源 | 忽略参数 | 文件头优先 | 文件头优先 | 文件头优先 | `Execute` 参数优先 | 同左 |
| 入口返回值 | 无 | 字符串族 | 字符串族 + error | 字符串族 + error | `(ptr,len)` | core `(ptr,len)` / WIT `string` |
| 并发 Execute | ✅ | ✅（池） | ✅ | ✅ | ✅ | ✅ |
| ctx 能中断执行 | ❌ | ❌（仅入口检查） | ❌（仅 Eval 期） | ⚠️ 需安全模式 + Cancel | ✅ | ✅（可选更强） |
| 沙箱 | ❌ | ❌ | ❌ | ✅ | ✅ | ✅ |
