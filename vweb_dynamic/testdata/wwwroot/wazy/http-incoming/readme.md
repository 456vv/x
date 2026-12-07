# http-incoming —— 用 Go 写的 wasi:http 服务端 guest（fixture）

`../http-incoming.wasm` 是这个目录的 Go 源码编出来的组件，供
`Test_component_ExecuteHTTP` 验证 `Wazy.ExecuteHTTP`（把组件当 `net/http.Handler`）。

## 它做什么

每个请求都回：

```
HTTP/1.1 200 OK
content-type: text/plain

method=Method::<M> path=<pathQ>\n
```

`<M>` 是 WIT `variant method` 里的 Rust Debug 名字（`Get` / `Post` / …），
`<pathQ>` 是 `incoming-request.path-with-query` 拿到的原始路径 + query。
这个回应足以证明「请求句柄传进 guest、method/path 读得出来、响应句柄被宿主
捕获、body 走 stream 回写」四段链路都通。

## 编译

需要 [TinyGo](https://tinygo.org/) 0.45+（本仓库用 0.45.0 验证）与 `wasm-tools`
（TinyGo 的 `-target=wasip2` 会自己调用它做 component new）。

```sh
# 在 testdata/wwwroot/wazy/http-incoming 目录里
tinygo build -target=wasip2 -no-debug -wit-package wit -wit-world handler \
    -o ../http-incoming.wasm .
```

- `-no-debug` 去掉 DWARF：554 KB → 36 KB。
- `wit/package.wit` 是本 fixture 自己的世界（`world handler`）；`wit/deps/` 是从
  仓库根的 `wit/deps/` 复制来的 wasi 包（`wasi:http` 依赖 io/clocks/random/cli
  等），复制过来只为让这条命令独立可跑。
- 之所以不是 `world wasi:http/proxy`：TinyGo 的 wasip2 运行时会自带
  `wasi:io/streams`、`wasi:cli/stdout`、`wasi:random/random` 的导入，`handler`
  只声明这几项 + `wasi:http/types`，比标准 proxy 世界要求宿主提供的东西更少。

## 源码为什么长这样（手写 Canonical ABI）

TinyGo 没有 wit-bindgen 生成的绑定，所以 `main.go` 直接按 Canonical ABI 写
`//go:wasmimport` / `//go:wasmexport`（这两个指令允许名字里出现 `@` `#` `[` `]`）。
两条规则：

1. **扁平返回值宽度 > 1 时改用 retptr**：调用方在参数末尾多传一个指针，callee
   把结果写进那块内存。例：`[method]outgoing-response.body`
   是 `(self, ret) -> ()`。
2. **variant 的 payload 逐槽 join**：`result` / `option` 的 discriminant 占一个
   i32，后面按「各 case payload 的最大宽度」逐槽合并。本仓库 vendored 的
   `wasi:http@0.2.12` 用了 WIT 的 `result` / `result<T>` 简写，所以
   `set-status-code` / `body` / `write` 的错误侧是 unit（宽度小），而
   `response-outparam.set`、`outgoing-body.finish` 的错误侧是完整 `error-code`
   （最宽 payload 是 `option<field-size-payload>`），扁平宽度 8/7 —— 这就是
   `main.go` 里那几个「多出来」的 `uint32`/`uint64` 参数的来历。

宿主往 guest 内存写字符串（`method` 的 `other(string)`、`path-with-query` 的
`string`）用的 `cabi_realloc` 由 TinyGo 运行时导出，不用自己写；guest 侧只读
不释放（本包的 `ExecuteHTTP` 一个请求一个实例，泄漏有界）。

## 改动后怎么验证

```sh
go test -run Test_component_ExecuteHTTP -v .
```
