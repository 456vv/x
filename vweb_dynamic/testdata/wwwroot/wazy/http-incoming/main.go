//go:build wasip2

// http-incoming 是一个 **用 Go（TinyGo）写的 wasi:http 服务端 guest**，
// 用来替代原先从 wazy 仓库拷来的 Rust fixture（源码见 readme.md）。
//
// 行为：每个请求回 200 + text/plain + "method=Method::<M> path=<pathQ>\n"。
//
// 这里直接手写 Canonical ABI 的扁平签名——TinyGo 的 //go:wasmimport /
// //go:wasmexport 允许 @ # [ ] 出现在名字里，因此不需要 wit-bindgen。
//
// 需要记住的两条 ABI 规则：
//
//  1. 扁平返回值宽度 > 1 时，调用方在参数末尾多传一个 retptr，callee 把
//     结果写进那块内存（如 [method]outgoing-response.body）。
//  2. `result`/`option` 这类 variant：discriminant 占 1 个 i32，后面跟着
//     各 case payload 的「逐槽合并」（join）；只有 join 结果恰好 1 个 i32
//     时才会被压进这个 i32 的低位（如 [method]fields.set）。
//
// 注意本仓库 wit/deps 里的 wasi:http 0.2.12 用的是 WIT 的 `result` /
// `result<T>` 简写（= 另一个 case 的 payload 是 unit），所以
// set-status-code / body / write 的错误侧是 unit，宽度比 error-code 小得多；
// 而 response-outparam.set 与 outgoing-body.finish 的错误侧是完整的
// error-code（含 DNS-error-payload 等宽 record），扁平宽度是 8/7 —— 这些
// 数字就是下面这些签名的来历。
package main

import "unsafe"

// ---- wasi:http/types@0.2.12 的导入 ----

//go:wasmimport wasi:http/types@0.2.12 [constructor]fields
func fieldsNew() uint32

// result<_, header-error>：header-error 的 case 全无 payload，但 tag 之后仍占
// 1 个槽 → 宽度 2 → retptr。
//
//go:wasmimport wasi:http/types@0.2.12 [method]fields.set
func fieldsSet(self, namePtr, nameLen, valuePtr, valueLen, ret uint32)

//go:wasmimport wasi:http/types@0.2.12 [constructor]outgoing-response
func outgoingResponseNew(headers uint32) uint32

// set-status-code: func(...) -> result   （result<_, _>，宽度 1，没有 payload）
//
//go:wasmimport wasi:http/types@0.2.12 [method]outgoing-response.set-status-code
func outgoingResponseSetStatus(self, code uint32) uint32

// body: func() -> result<outgoing-body> → 宽度 2 → retptr
//
//go:wasmimport wasi:http/types@0.2.12 [method]outgoing-response.body
func outgoingResponseBody(self, ret uint32)

// method 的 other(string) 让宽度变 3 → retptr
//
//go:wasmimport wasi:http/types@0.2.12 [method]incoming-request.method
func incomingRequestMethod(self, ret uint32)

// path-with-query: func() -> option<string>：option 的 tag + string 的 (ptr,len)
// 共 3 个扁平值 → retptr。宿主按 ABI 用 cabi_realloc 在 guest 内存里分配字符串。
//
//go:wasmimport wasi:http/types@0.2.12 [method]incoming-request.path-with-query
func incomingRequestPathWithQuery(self, ret uint32)

// response-outparam.set(param, response: result<outgoing-response, error-code>)：
// 错误侧是完整 error-code（最宽 payload 是 option<field-size-payload> = 6 个
// 扁平值），合并后 8 个扁平值 → 参数共 9 个（第 5 个是 i64）。
//
//go:wasmimport wasi:http/types@0.2.12 [static]response-outparam.set
func responseOutparamSet(self, disc, s0, s1 uint32, s2 uint64, s3, s4, s5, s6 uint32)

// write: func() -> result<output-stream> → 宽度 2 → retptr
//
//go:wasmimport wasi:http/types@0.2.12 [method]outgoing-body.write
func outgoingBodyWrite(self, ret uint32)

// blocking-write-and-flush: func(contents: list<u8>) -> result<_, stream-error>
// stream-error 的 join 是 2 个槽 → 结果宽度 3 → retptr
//
//go:wasmimport wasi:io/streams@0.2.12 [method]output-stream.blocking-write-and-flush
func outputStreamWriteAndFlush(self, ptr, len, ret uint32)

// finish: func(trailers: option<trailers>) -> result<_, error-code> → 结果宽度 8 → retptr
//
//go:wasmimport wasi:http/types@0.2.12 [static]outgoing-body.finish
func outgoingBodyFinish(self, trailersTag, trailers, ret uint32)

// ---- 内存 / ABI 工具 ----

// retArea 是「间接返回」用的结果区，取最大的一种结果布局（8 个 i32/i64 槽）留足空间。
var retArea [8]uint64

var retBytes = unsafe.Slice((*byte)(unsafe.Pointer(&retArea[0])), 64)

func retPtr() uint32 { return uint32(uintptr(unsafe.Pointer(&retArea[0]))) }

func retU8(off int) byte { return retBytes[off] }

func retU32(off int) uint32 {
	b := retBytes[off:]
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func ptrOf(b []byte) uint32 { return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(b)))) }

// ---- 素材 ----

var (
	headerName  = []byte("content-type")
	headerValue = []byte("text/plain")
)

// methodNames 与 wit/deps/wasi-http-0.2.12 里 variant method 的 case 顺序一致。
var methodNames = [...]string{"Get", "Head", "Post", "Put", "Delete", "Connect", "Options", "Trace", "Patch", "Other"}

// setHeader 设一个单值 header：value 是 list<field-value> = list<list<u8>>，
// 每个元素 8 字节 (ptr,len)。
func setHeader(fields uint32, name, value []byte) {
	var elem [2]uint32
	elem[0] = ptrOf(value)
	elem[1] = uint32(len(value))
	fieldsSet(fields, ptrOf(name), uint32(len(name)),
		uint32(uintptr(unsafe.Pointer(&elem[0]))), 1, retPtr())
}

// methodName 读 incoming-request.method，返回 Rust Debug 里的名字（Get/Post/…）。
func methodName(req uint32) string {
	incomingRequestMethod(req, retPtr())
	if tag := int(retU8(0)); tag >= 0 && tag < len(methodNames) {
		return methodNames[tag]
	}
	return "Other"
}

// pathWithQuery 读 incoming-request.path-with-query（option<string>）。
//
// 字符串是宿主通过 cabi_realloc 在 guest 线性内存里分配的，这里只读、不释放：
// 本包的 ExecuteHTTP 每个请求新建一个组件实例、请求结束就关掉，泄漏有界。
// （要释放可以调 cabi_realloc(ptr, len, 1, 0)，但那个导出在 TinyGo 运行时里，
// Go 侧没有可调用的符号。）
func pathWithQuery(req uint32) string {
	incomingRequestPathWithQuery(req, retPtr())
	if retU8(0) == 0 { // option::none
		return ""
	}
	n := retU32(8)
	if n == 0 {
		return ""
	}
	return string(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(retU32(4)))), n))
}

// handle 是导出的 wasi:http/incoming-handler#handle。
// 参数 (own<incoming-request>, own<response-outparam>)，各是一个 i32 句柄。
//
//go:wasmexport wasi:http/incoming-handler@0.2.12#handle
func handle(req, responseOut uint32) {
	body := []byte("method=Method::" + methodName(req) + " path=" + pathWithQuery(req) + "\n")

	// fields → outgoing-response（构造即转移所有权），先设 content-type 再设状态码。
	fields := fieldsNew()
	setHeader(fields, headerName, headerValue)
	resp := outgoingResponseNew(fields)
	outgoingResponseSetStatus(resp, 200)

	// body 必须在 response-outparam.set 之前取：set 会吃掉 response 的所有权。
	outgoingResponseBody(resp, retPtr())
	if retU8(0) != 0 {
		return
	}
	bodyHandle := retU32(4)

	// result 的 ok 分支：disc=0，payload 是第一个槽（own<outgoing-response> 句柄）。
	responseOutparamSet(responseOut, 0, resp, 0, 0, 0, 0, 0, 0)

	outgoingBodyWrite(bodyHandle, retPtr())
	if retU8(0) != 0 {
		return
	}
	stream := retU32(4)
	outputStreamWriteAndFlush(stream, ptrOf(body), uint32(len(body)), retPtr())
	// trailers: option<own<trailers>> = none → (tag 0, payload 0)
	outgoingBodyFinish(bodyHandle, 0, 0, retPtr())
}

func main() {}
