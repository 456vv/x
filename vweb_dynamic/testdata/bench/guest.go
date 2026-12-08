// guest.go — vweb_dynamic 性能基准用的 TinyGo guest（core module，wasip1）。
//
// 它实现与另外四个引擎**完全相同的渲染结果**（见 bench_test.go 的
// TestBenchWorkloadParity），因此结果可以直接横向对比。
//
// 四个入口分别对应「点对象 → 页面」的四种取数策略（成本拆解用）：
//
//	Noop()                只实例化 + 调一次空入口 → 量固定开销（实例化 + _initialize）
//	Render()            逐项走 tf_*：tf_root_get + tf_stringify×2（当前默认写法）
//	RenderJSON()        批量：Items 一次 tf_stringify_json，guest 内解析
//	RenderFlat(ptr, n)  扁平参数：[]int32 直接传进来，0 次宿主调用
//
// 输出统一是：
//
//	Render*      → "T|0:1;1:2;...;"
//	RenderFlat   → "0:1;1:2;...;"
//
// 入口都返回指向 (ptr,len) 描述符的指针（//go:wasmexport 只允许一个返回值）。
//
// 构建（TinyGo 0.45 + Binaryen）：
//
//	set WASMOPT=I:\Goo\binaryen\bin\wasm-opt.exe
//	tinygo build -no-debug -o testdata/bench/guest.wasm \
//	    -target=wasip1 -buildmode=c-shared testdata/bench/guest.go
//
// ABI 说明见 testdata/wwwroot/wazy/general.go 与 docs/wasm.md。
package main

import (
	"strconv"
	"unsafe"
)

// ---- host 导出（模块名固定 env）----

//go:wasmimport env tf_protocol_version
func tfProtocolVersion() int32

//go:wasmimport env tf_stringify
func tfStringify(handle uint64, outPtr, outCap uint32) uint32

//go:wasmimport env tf_stringify_json
func tfStringifyJSON(handle uint64, outPtr, outCap uint32) uint32

//go:wasmimport env tf_root_handle
func tfRootHandle() uint64

//go:wasmimport env tf_root_get
func tfRootGet(rootHandle uint64, keyPtr, keyLen uint32) uint64

//go:wasmimport env tf_root_get_path
func tfRootGetPath(rootHandle uint64, pathPtr, pathLen uint32) uint64

//go:wasmimport env tf_root_json
func tfRootJSON(rootHandle uint64, pathPtr, pathLen, outPtr, outCap uint32) int32

//go:wasmimport env tf_root_i64
func tfRootI64(rootHandle uint64, pathPtr, pathLen, outPtr, outCap uint32) int32

//go:wasmimport env tf_root_len
func tfRootLen(rootHandle uint64, pathPtr, pathLen uint32) int32

//go:wasmimport env tf_drop
func tfDrop(handle uint64)

// ---- 缓冲：必须是包级变量，宿主在入口返回后才读内存 ----

var (
	output  []byte    // 渲染结果（跨调用复用，避免每次分配）
	outDesc [2]uint32 // (ptr,len) 描述符
	keyBuf  []byte    // 下标 key 的复用缓冲
	jsonBuf []byte    // tf_stringify_json / tf_root_json 的复用缓冲
	i64Buf  []int64   // tf_root_i64 的复用缓冲

	kTitle = []byte("Title")
	kItems = []byte("Items")
)

// ptrOf 取切片首字节地址，作为 Canonical ABI 的 ptr。
func ptrOf(b []byte) uint32 {
	if len(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

// ptrOfI64 同 ptrOf，但作用于 []int64（tf_root_i64 的落点）。
func ptrOfI64(b []int64) uint32 {
	if len(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

// grow 保证 output 末尾还能再写 n 个字节（只扩容量，不改长度）。
func grow(n int) []byte {
	if cap(output)-len(output) >= n {
		return output
	}
	nb := make([]byte, len(output), (len(output)+n)*2)
	copy(nb, output)
	return nb
}

// exportBody 返回 (ptr,len) 描述符地址。
func exportBody() uint32 {
	outDesc[0] = ptrOf(output)
	outDesc[1] = uint32(len(output))
	return uint32(uintptr(unsafe.Pointer(&outDesc[0])))
}

// appendStringify 把句柄渲染出的文本追加到 output（探测 + 写入两次调用）。
func appendStringify(h uint64) {
	if h == 0 {
		return
	}
	n := tfStringify(h, 0, 0)
	if n == 0 || n == 0xFFFFFFFF {
		return
	}
	for try := 0; try < 2; try++ {
		start := len(output)
		output = grow(int(n))
		output = output[:start+int(n)] // 扩长度，ptr 才是有效可写地址
		ret := tfStringify(h, ptrOf(output[start:]), n)
		if ret <= n {
			output = output[:start+int(ret)]
			return
		}
		n = ret // 长度在两次调用之间变了，扩容重试
	}
}

// stringifyJSON 把句柄序列化成 JSON 字节串（探测 + 写入两次调用）。
func stringifyJSON(h uint64) []byte {
	if h == 0 {
		return nil
	}
	n := tfStringifyJSON(h, 0, 0)
	if n == 0 || n == 0xFFFFFFFF {
		return nil
	}
	if cap(jsonBuf) < int(n) {
		jsonBuf = make([]byte, n)
	}
	jsonBuf = jsonBuf[:n]
	if ret := tfStringifyJSON(h, ptrOf(jsonBuf), n); ret > n {
		jsonBuf = make([]byte, ret)
		ret = tfStringifyJSON(h, ptrOf(jsonBuf), ret)
		jsonBuf = jsonBuf[:ret]
	}
	return jsonBuf
}

// rootJSON 按路径取一段 JSON —— **一次**宿主调用（tf_root_json 把
// 「取值 + 序列化 + 写回」合成一步），只有缓冲不够时才重试一次。
func rootJSON(root uint64, path []byte) []byte {
	if root == 0 {
		return nil
	}
	n := tfRootJSON(root, ptrOf(path), uint32(len(path)), ptrOf(jsonBuf), uint32(cap(jsonBuf)))
	if n < 0 {
		return nil
	}
	if cap(jsonBuf) < int(n) {
		jsonBuf = make([]byte, n)
		n = tfRootJSON(root, ptrOf(path), uint32(len(path)), ptrOf(jsonBuf), uint32(len(jsonBuf)))
		if n < 0 || int(n) > cap(jsonBuf) {
			return nil
		}
	}
	jsonBuf = jsonBuf[:n]
	return jsonBuf
}

// rootI64 按路径取整数切片 —— 一次宿主调用，返回的切片直接可用（零解析）。
func rootI64(root uint64, path []byte) []int64 {
	if root == 0 {
		return nil
	}
	// 先按当前容量试写；容量不足（或第一次 cap=0）时按返回的元素个数扩容重试。
	n := tfRootI64(root, ptrOf(path), uint32(len(path)), ptrOfI64(i64Buf), uint32(cap(i64Buf)*8))
	if n < 0 {
		return nil
	}
	if cap(i64Buf) < int(n) {
		i64Buf = make([]int64, n)
		n = tfRootI64(root, ptrOf(path), uint32(len(path)), ptrOfI64(i64Buf), uint32(cap(i64Buf)*8))
		if n < 0 || int(n) > cap(i64Buf) {
			return nil
		}
	}
	return i64Buf[:n]
}

// appendKey 把下标写进 keyBuf，返回 (ptr,len)。
func appendKey(i int) (uint32, uint32) {
	keyBuf = strconv.AppendInt(keyBuf[:0], int64(i), 10)
	return ptrOf(keyBuf), uint32(len(keyBuf))
}

// appendJSONInts 把 "[1,2,3]" 直接渲染成 "0:1;1:2;2:3;"（不建中间切片）。
// 真实页面可以直接用 encoding/json，这里手写是为了零分配、纯粹对比「桥」的成本。
func appendJSONInts(raw []byte) {
	idx := 0
	for i := 0; i < len(raw); {
		neg := false
		if raw[i] == '-' {
			neg = true
			i++
		}
		if i >= len(raw) || raw[i] < '0' || raw[i] > '9' {
			i++ // '[' ',' ']' 等分隔符 / 空白
			continue
		}
		v := 0
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			v = v*10 + int(raw[i]-'0')
			i++
		}
		if neg {
			v = -v
		}
		output = strconv.AppendInt(output, int64(idx), 10)
		output = append(output, ':')
		output = strconv.AppendInt(output, int64(v), 10)
		output = append(output, ';')
		idx++
	}
}

// Noop 什么也不做：用来量「实例化 + _initialize」的固定开销。
//
//go:wasmexport Noop
func Noop() uint32 {
	output = output[:0]
	return exportBody()
}

// sink 让 Spin 的循环无法被编译器优化掉。
var sink uint64

// Spin 是死循环：用于验证「请求取消能否打断 guest」。
//
//go:wasmexport Spin
func Spin() uint32 {
	for {
		sink++
	}
}

// Render 是逐项取数版本：每个元素 3 次宿主调用（tf_root_get + tf_stringify×2）。
//
//go:wasmexport Render
func Render() uint32 {
	output = output[:0]
	if tfProtocolVersion() != 1 {
		return exportBody()
	}
	root := tfRootHandle()
	if root == 0 {
		return exportBody()
	}

	appendStringify(tfRootGetPath(root, ptrOf(kTitle), uint32(len(kTitle))))
	output = append(output, '|')

	// Items：一次取到切片句柄，之后按下标取元素（不再解析路径）
	slice := tfRootGetPath(root, ptrOf(kItems), uint32(len(kItems)))
	if slice != 0 {
		n := tfRootLen(slice, 0, 0)
		for i := 0; i < int(n); i++ {
			kp, kl := appendKey(i)
			h := tfRootGet(slice, kp, kl)
			output = strconv.AppendInt(output, int64(i), 10)
			output = append(output, ':')
			appendStringify(h)
			output = append(output, ';')
			tfDrop(h)
		}
		tfDrop(slice)
	}
	return exportBody()
}

// RenderJSON 是批量版本：**一次** tf_root_json 拿整段 Items 的 JSON，
// guest 内解析。256 项时宿主调用从 768 次降到 1 次（首次缓冲不够时 2 次）。
//
//go:wasmexport RenderJSON
func RenderJSON() uint32 {
	output = output[:0]
	root := tfRootHandle()
	if root == 0 {
		return exportBody()
	}

	appendStringify(tfRootGetPath(root, ptrOf(kTitle), uint32(len(kTitle))))
	output = append(output, '|')
	appendJSONInts(rootJSON(root, kItems))
	return exportBody()
}

// RenderI64 是零解析的批量版本：一次 tf_root_i64 直接把 Items 展开成
// guest 内存里的 []int64，连 JSON 都不用解析。
//
//go:wasmexport RenderI64
func RenderI64() uint32 {
	output = output[:0]
	root := tfRootHandle()
	if root == 0 {
		return exportBody()
	}

	appendStringify(tfRootGetPath(root, ptrOf(kTitle), uint32(len(kTitle))))
	output = append(output, '|')
	for i, v := range rootI64(root, kItems) {
		output = strconv.AppendInt(output, int64(i), 10)
		output = append(output, ':')
		output = strconv.AppendInt(output, v, 10)
		output = append(output, ';')
	}
	return exportBody()
}

// RenderFlat 是扁平参数入口：宿主 Execute("RenderFlat", out, nil, items)，
// items 是 []int32，被 witgo 扁平化成 (ptr, 元素个数)，入口里 0 次宿主调用。
//
//go:wasmexport RenderFlat
func RenderFlat(ptr, n uint32) uint32 {
	output = output[:0]
	if n > 0 {
		arr := unsafe.Slice((*int32)(unsafe.Pointer(uintptr(ptr))), int(n))
		for i, v := range arr {
			output = strconv.AppendInt(output, int64(i), 10)
			output = append(output, ':')
			output = strconv.AppendInt(output, int64(v), 10)
			output = append(output, ';')
		}
	}
	return exportBody()
}

// main 是 wasi target 要求的空函数（宿主不直接调用）。
func main() {}
