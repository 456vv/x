# 快速开始

本文按「最小可运行」组织：先跑通模板引擎，再换 Go 解释器，最后跑 WASM。每个引擎的细节见
[engines.md](engines.md)，WASM 专项见 [wasm.md](wasm.md)。

## 安装

```bash
go get github.com/456vv/x/vweb_dynamic
```

下游（引用本模块的工程）还要在自己的 `go.mod` 里加一行 `replace`，然后 `go mod tidy`——
`Yaegi2` 引擎用的是改过的 yaegi v2 fork，而 `replace` 只在主模块生效、不会传递：

```
replace github.com/traefik/yaegi/v2 => github.com/456vv/x/yaegi_v2/v2 v2.0.0-20261221135156-42273a740234
```

不加这行会拉到官方 `github.com/traefik/yaegi/v2 v2.0.2`，构建报 `unknown field SourceProvider in struct literal of type vm.Options`。
（fork 的 `go.mod` 保留了原模块路径 `github.com/traefik/yaegi/v2`，所以必须经 `replace` 映射，
不能直接 `require github.com/456vv/x/yaegi_v2/v2`；用 `go.work` 时这行可以写在 `go.work` 里。）

要求 Go 1.26+。

## 通用模型（六步）

```go
var p vweb_dynamic.<Engine>   // 1. 选引擎
p.SetPath(root, page)         // 2. 指定根目录与页面路径（用于 file= 与入口名推导）
p.ParseFile(path)             // 3. 解析（Parse / ParseText 同义）
defer p.Close()               // 6. 释放
p.Execute(entry, out, in...)  // 4. 执行入口（可并发）
p.ExecuteContext(ctx, ...)    // 5. 需要取消/超时用这个
```

要点：

- `out` 不能是 `nil`；未解析就 `Execute` 会返回 `errTemplateNotParse`。
- `in...` 会原样传给入口函数；`in[0]` 若实现 `vweb.DotContexter`，`Execute` 会顺手取它的 `ctx`。
- 同一个实例：`Parse*` / `Close` 与并发 `Execute` 的关系见各引擎的「并发」小节。

## 示例 1：模板页面（Template）

页面 `wwwroot/hello.tmpl`：

```tmpl
//单一参数
Hello, {{.}}
```

```tmpl
//多个参数
Hello, {{index . 0}}
{{ if . }}{{ Len . }}{{ end }}
```
说明：**模板点就是 `Execute` 的可变参数组成的 `[]any` 多个参数**，所以取第一个参数要写 `{{index . 0}}`；
`Len .` 拿到的是「参数个数」。`Len` 来自全局 `TemplateFunc`，无需自己实现。如果 `len([]any)==1` 则直接使用 `{{.}}`取得对象。

```go
package main

import (
	"bytes"
	"fmt"
	"log"

	"github.com/456vv/x/vweb_dynamic"
)

func main() {
	var tp vweb_dynamic.Template
	tp.SetPath("./wwwroot/", "hello.tmpl")
	if err := tp.ParseFile("./wwwroot/hello.tmpl"); err != nil {
		log.Fatal(err)
	}

	var out bytes.Buffer
	if err := tp.Execute("", &out, "World"); err != nil { // Template 忽略入口名参数
		log.Fatal(err)
	}
	fmt.Println(out.String()) // Hello, World / 1
}
```

## 示例 2：Go 页面（Yaegi2 / Yaegi / Ixgo）

页面 `wwwroot/hello.go`：

```go
// entryName=Main
package main

import "this"

func Main(dot any) string {
	return "Hello, " + this.Str(dot)
}
```

`this` 是模板函数包（对应全局 `TemplateFunc`），`this.Str` 需先注册：

```go
func init() {
	vweb_dynamic.ExtendPackage("Str",func(v any) string { return fmt.Sprint(v) }}
}
```

宿主：

```go
var pg vweb_dynamic.Yaegi2
pg.SetPath("./wwwroot", "hello.go")
if err := pg.ParseFile("./wwwroot/hello.go"); err != nil {
	log.Fatal(err)
}
defer pg.Close()

var out bytes.Buffer
if err := pg.Execute("", &out, "World"); err != nil { // 入口由 // entryName= 指定
	log.Fatal(err)
}
fmt.Println(out.String()) // Hello, World
```

把 `Yaegi2` 换成 `Yaegi` 或 `Ixgo` 即可换解释器（页面写法基本一致，差异见 [engines.md](engines.md)）。

## 示例 3：WASM 页面（Wazy / Wazero）

guest 侧（TinyGo）导出 `Main`，返回 `(ptr,len)`；宿主侧：

```go
w := &vweb_dynamic.Wazy{
	RootAsFirstArg: true,  // in[0] 只作为 root 对象，不传给入口函数
	Interpreter:    false, // true 强制解释器引擎（便于和编译器对比）
}
w.SetPath("./wwwroot/", "render.wasm")
if err := w.ParseFile("./wwwroot/render.wasm"); err != nil {
	log.Fatal(err)
}
defer w.Close()

var out bytes.Buffer
if err := w.Execute("Main", &out, dot); err != nil { // 入口就是 guest 的导出名
	log.Fatal(err)
}
```

guest 里通过 `env.tf_*` 取数据（见 [wasm.md](wasm.md)）：

```go
//go:wasmimport env tf_root_handle
func tfRootHandle() uint64
```

## 和 vweb 一起用

`vweb_dynamic` 的 `Execute(name, out, in...)` 与 vweb 的「动态页面」钩子形状一致：
把页面类型实例、`SetPath(root, page)`、再 `ParseFile` 交给框架即可；`in[0]` 传 vweb 的
上下文点对象时，`Execute` 会自动使用它携带的 `context.Context`，从而支持请求超时/断开。

## 选择引擎的快速判断

| 你想做的事 | 选 |
|---|---|
| 只要模板语法、要快、不需要沙箱 | `Template` |
| 页面要写 Go，且要求**能限制资源、限制 import** | `Yaegi2` + `Yaegi2.Host` |
| 页面要写 Go，需要**能反射看到页面类型的方法** | `Yaegi2` + AOT 副本（见 [engines.md](engines.md#yaegi2)） |
| 页面要写 Go，环境里已经有 ixgo/yaegi v1 生态 | `Ixgo` / `Yaegi` |
| 页面用别的语言写（TinyGo/Rust/C），要强隔离 | `Wazy`（推荐）或 `Wazero` |
| 页面是需要 `wasi:cli` / 组件的真组件 | `Wazy`（component 形态） |
