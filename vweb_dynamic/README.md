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

所有引擎都实现同样的六个方法，**切换引擎只改一个类型名**：

```go
SetPath(root, page string)
Parse(r io.Reader) error
ParseText(name, content string) error
ParseFile(path string) error
Execute(name string, out io.Writer, in ...any) error
ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) error
Close() error
```

| 引擎 | 页面是什么 | 入口返回 | 运行时依赖 | 隔离能力 |
|---|---|---|---|---|
| [`Template`](docs/engines.md#template) | 模板文本（支持语法块、多返回值、`{{loose}}`、`{{return}}`） | 直接写 `out` | 内置 `internal/template`（`text/template` 分支） | 无（能力由 FuncMap 决定） |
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

> **下游项目（引用本模块的工程）要在自己的 `go.mod` 里加一行 `replace`**：`Yaegi2` 引擎依赖改过的
> yaegi v2 fork，而 Go 的 `replace` 只在主模块生效、不会随依赖传递。加完再 `go mod tidy`：
>
> ```
> replace github.com/traefik/yaegi/v2 => github.com/456vv/x/yaegi_v2/v2 v2.0.0-20261221135156-42273a740234
> ```
>
> 不加这行会去拉官方 `github.com/traefik/yaegi/v2 v2.0.2`，构建报 `unknown field SourceProvider in struct literal of type vm.Options` 之类的错
> （fork 保留了原模块路径 `github.com/traefik/yaegi/v2`，所以只能经 `replace` 映射，不能直接 `go get github.com/456vv/x/yaegi_v2/v2`）。
> 用 `go.work` 的话，这一行写在 `go.work` 里也行。

**① 模板引擎**（页面就是模板）：

```go
var tp vweb_dynamic.Template
tp.SetPath("./wwwroot/", "index.tmpl")
if err := tp.ParseFile("./wwwroot/index.tmpl"); err != nil {
	log.Fatal(err)
}

var out bytes.Buffer
// Template 忽略入口名参数，执行整份文件模板；
// 模板点是 Execute 的可变参数（[]any），单个参数用 {{.}} 取，多参数用{{index . 0}} 
if err := tp.Execute("", &out, "World"); err != nil {
	log.Fatal(err)
}
defer tp.Close()
fmt.Println(out.String()) // 模板内容：Hello, {{.}}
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

## 性能

五个引擎跑**同一份页面**（「标题 + 列表」渲染，输出逐字节相同）的实测对比见
**[docs/benchmark.md](docs/benchmark.md)**：载入（热重载）、串行解释执行、并行执行三张表，
外加「固定开销 / 每项开销」的拆分，可一条命令复现。

- **模板最快，`Yaegi2` 紧随其后**：小页面 `Template` 领先；页面越大 `Yaegi2` 越占优
  （Go 页面里的循环是原生代码，text/template 每个动作都要走反射）。
- **`Yaegi`（v1）比 `Yaegi2` 慢数倍**：同一份页面 v2 快 4 倍以上，且 v2 才有安全模式与资源上限。
- **WASM 的成本是「每次 `Execute` 新建模块实例」**：固定开销 `Wazero` 明显高于 `Wazy`，
  大页面能摊薄，大量极小页面不划算；逐项走 `tf_*` 时并行几乎不涨（句柄表是引擎级共享锁），
  改用批量接口 `tf_root_json` / `tf_root_i64` 或扁平参数才跑得满多核。
- **热重载成本差两个数量级**：`Template` 毫秒级、`Yaegi` 十几毫秒、
  `Wazero`/`Wazy` 一百多毫秒、`Yaegi2` 约 0.4 秒。

WASM 那一列为什么是这样、以及怎么把它压下去（批量取数 / 扁平参数 / 关掉每次调用的
ctx 监听 / 实例复用池），见 **[docs/wasm-performance.md](docs/wasm-performance.md)**：
256 项页面 3.4 ms → 0.88 ms，固定开销 1.46 ms → 115 µs（`ReuseInstances`），
每次执行的内存从 512 KiB 降到 13 KiB。

## 文档

| 文档 | 内容 |
|---|---|
| [docs/getting-started.md](docs/getting-started.md) | 安装、第一个页面、逐引擎最小可运行示例、与 vweb 的接法 |
| [docs/engines.md](docs/engines.md) | 六个引擎详解：页面写法、文件头、入口解析、参数与返回值、并发、限制 |
| [docs/wasm.md](docs/wasm.md) | WASM 专项：`tf_*` 桥、core module 与 component、guest 构建、WIT 契约、沙箱 |
| [docs/api.md](docs/api.md) | 导出 API 一览（类型 / 方法 / 字段 / 函数 / 错误） |
| [docs/benchmark.md](docs/benchmark.md) | 五个引擎的性能基准：载入 / 串行解释 / 并行执行对比表（可复现） |
| [docs/wasm-performance.md](docs/wasm-performance.md) | WASM 性能拆解与优化清单：固定开销 / 逐项桥 / 3 个可落地改法 |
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
- 五个引擎有统一的性能基准 + 「输出逐字节一致」校验（`bench_test.go`），
  结果见 [docs/benchmark.md](docs/benchmark.md)，页面与原始数据在 [testdata/bench/](testdata/bench)。
- API 以 `pkg.go.dev` 为准，本文档只描述**导出 API 与可见行为**。

## 许可

本仓库未附 LICENSE 文件，使用前请与作者确认。
