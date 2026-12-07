# vweb_dynamic

[![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](https://go.dev)
[![pkg.go.dev](https://pkg.go.dev/badge/github.com/456vv/x/vweb_dynamic.svg)](https://pkg.go.dev/github.com/456vv/x/vweb_dynamic)

**把「页面」变成可以在运行期解析、热替换的动态模板**：同一套 API，支持 `text/template`、
三种 Go 源码解释器（ixgo / yaegi v1 / yaegi v2）和两种 WebAssembly 运行时
（wazero / wazy），用来给 [vweb](https://github.com/456vv/vweb) 之类的 Web 框架提供
「不用重启就能改的页面」。

```go
var page vweb_dynamic.Yaegi2              // 选一个引擎
page.SetPath("./wwwroot", "index.go")     // 根目录 + 页面路径
page.ParseFile("./wwwroot/index.go")      // 解析 / 热替换
defer page.Close()

var out bytes.Buffer
page.Execute("", &out, dot)               // 执行入口（并发安全）
```

---

## 它解决什么问题

| 需求 | vweb_dynamic 的做法 |
|---|---|
| 页面要能随时改、不重启 | `Parse*` 原子发布新快照，正在执行的请求继续用旧快照 |
| 页面想用 Go，但不想 `go build` | ixgo / yaegi / yaegi2 三个 Go 解释器后端 |
| 页面想用模板语法 | `Template` 后端（`text/template` + 语法块增强） |
| 页面想跑 WASM（多语言、强隔离） | `Wazero`（core module）/ `Wazy`（core + component） |
| 页面想调用宿主能力 | 全局 `TemplateFunc`（模板/页面里直接用）+ WASM 的 `tf_*` 句柄桥 |
| 页面来源不可信 | `Yaegi2.Host` 安全模式 / WASM 内存上限 + FS 挂载 |

## 六个引擎，一套接口

所有引擎都实现同样的六个方法，**切换引擎只改一个类型名**（`Template` 没有 `Close`，
它不持有外部资源）：

```go
SetPath(root, page string)
Parse(r io.Reader) error
ParseText(name, content string) error
ParseFile(path string) error
Execute(name string, out io.Writer, in ...any) error
ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
Close() error // Template 除外
```

| 引擎 | 页面是什么 | 入口返回 | 运行时依赖 | 隔离能力 |
|---|---|---|---|---|
| [`Template`](docs/engines.md#template) | 模板文本（支持语法块） | 直接写 `out` | `text/template` | 无（能力由 FuncMap 决定） |
| [`Ixgo`](docs/engines.md#ixgo) | Go 源码（Go+ 解释器） | `string`/`[]byte`/`io.Reader`/`Stringer` | `github.com/goplus/ixgo` | 无 |
| [`Yaegi`](docs/engines.md#yaegi) | Go 源码（yaegi v1） | 同上 + `error` | `github.com/traefik/yaegi` | 无 |
| [`Yaegi2`](docs/engines.md#yaegi2) | Go 包（yaegi v2，写盘后载入） | 同上 + `error` | `github.com/traefik/yaegi/v2` | **有**（`Yaegi2Host`） |
| [`Wazero`](docs/wasm.md) | core WASM（wasip1 / wasip2-core） | `(ptr,len)` → body | `github.com/tetratelabs/wazero` | **有**（内存/表上限、FS 挂载） |
| [`Wazy`](docs/wasm.md) | core WASM **或** component | core：`(ptr,len)`；component：WIT `string` | `github.com/samyfodil/wazy` | **有**（同上 + 组件 stdio/env 配置） |

> 后端矩阵：`Wazero` 与 `Wazy` 的 guest 侧 ABI 完全一致（同一份 `.wasm` 两边都能跑）；
> 只有 `Wazy` 支持 **component** 形态（wazero 没有组件模型，会在 `Parse` 阶段明确报错）。

## 30 秒上手

```bash
go get github.com/456vv/x/vweb_dynamic
```

**① 模板引擎**（页面就是模板）：

```go
var tp vweb_dynamic.Template
tp.SetPath("./wwwroot/", "index.tmpl")
if err := tp.ParseFile("./wwwroot/index.tmpl"); err != nil {
	log.Fatal(err)
}

var out bytes.Buffer
// Template 忽略入口名参数，执行整份文件模板；
// 模板点是 Execute 的可变参数（[]any），单个参数用 {{index . 0}} 取
if err := tp.Execute("", &out, "World"); err != nil {
	log.Fatal(err)
}
fmt.Println(out.String()) // 模板内容：Hello, {{index . 0}}
```

**② Go 页面**（页面就是 Go 源码，可 `import "this"` 调模板函数）：

```go
var pg vweb_dynamic.Yaegi2
pg.SetPath("./wwwroot", "index.go")
if err := pg.ParseFile("./wwwroot/index.go"); err != nil {
	log.Fatal(err)
}
defer pg.Close()

var out bytes.Buffer
if err := pg.Execute("", &out, dot); err != nil { // 入口名默认取文件头 // entryName=
	log.Fatal(err)
}
```

**③ WASM 页面**（TinyGo / Rust / C 编出来的模块）：

```go
w := &vweb_dynamic.Wazy{RootAsFirstArg: true} // 第一个参数当作 root 对象
w.SetPath("./wwwroot/", "render.wasm")
if err := w.ParseFile("./wwwroot/render.wasm"); err != nil {
	log.Fatal(err)
}
defer w.Close()

var out bytes.Buffer
if err := w.Execute("Main", &out, dot); err != nil { // guest 用 tf_root_handle() 取 dot
	log.Fatal(err)
}
```

## 文档

| 文档 | 内容 |
|---|---|
| [docs/getting-started.md](docs/getting-started.md) | 安装、第一个页面、逐引擎最小可运行示例、与 vweb 的接法 |
| [docs/engines.md](docs/engines.md) | 六个引擎详解：页面写法、文件头、入口解析、参数与返回值、并发、限制 |
| [docs/wasm.md](docs/wasm.md) | WASM 专项：`tf_*` 桥、core module 与 component、guest 构建、WIT 契约、沙箱 |
| [docs/api.md](docs/api.md) | 导出 API 一览（类型 / 方法 / 字段 / 函数 / 错误） |
| [docs/notes.md](docs/notes.md) | 注意事项与常见坑（入口名规则、`TemplateFunc` 注入时机、ctx 取消差异、安全边界） |

## 核心概念速查

- **页面（page）**：一份模板文本、Go 源码或 WASM 二进制，由 `Parse*` 载入。
- **入口（entry）**：页面里的一个函数（或 WASM 导出），由 `Execute(name, ...)` 调用。
- **模板点（dot）**：`Execute` 的可变参数；第一个若是 `vweb.DotContexter` 会顺带取 `ctx`。
- **模板函数（TemplateFunc）**：全局 `template.FuncMap`。模板里直接用名字调用；Go 页面里
  `import "this"` 后调用；WASM 里通过 `tf_lookup`/`tf_call` 调用。
- **文件头**：页面顶部 `// key=value` 注释，支持 `entryName`、`file`、`delimLeft`、`delimRight`。

## 状态

- 六个引擎都有回归测试（含真实 TinyGo 产物、真实 component、并发与取消用例）。
- WASM 的两条路径（core module / component）与两个后端（wazero / wazy）都有对比测试。
- API 以 `pkg.go.dev` 为准，本文档只描述**导出 API 与可见行为**。

## 许可

本仓库未附 LICENSE 文件，使用前请与作者确认。
