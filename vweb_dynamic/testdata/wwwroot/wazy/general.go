// general.go — vweb_dynamic 的 **wazy** 后端 guest 示例（TinyGo）
//
// 编译（TinyGo 0.45 + Binaryen 134 实测）：
//
//	# 1) 需要 Binaryen 的 wasm-opt（TinyGo 的 wasm 目标强依赖它，-opt=0 也一样）
//	set WASMOPT=I:\Goo\binaryen\bin\wasm-opt.exe
//
//	# 2) 实测可用：wasip1 + c-shared（只导入 wasi_snapshot_preview1，导出 _initialize）
//	tinygo build -no-debug -o render.wasm -target=wasip1 -buildmode=c-shared general.go
//
//	# 3) wasip2：TinyGo 默认会调 `wasm-tools component new` 生成**组件**，
//	#    而组件不允许裸 `env` 导入（我们的 tf_* 桥）。若想要「wasip2 的 core module」
//	#    （导入 wasi:io/clocks/random/filesystem/cli @0.2.12），把 target JSON 复制一份
//	#    并去掉 wit-package / wit-world 两个字段，再指定该 JSON：
//	#      %TEMP%\wasip2-core.json = D:\tinygo\targets\wasip2.json 去掉两个 wit 字段
//	set PATH=I:\Goo\binaryen\bin;%PATH%
//	tinygo build -no-debug -o render.wasm -target=%TEMP%\wasip2-core.json general.go
//
// 仓库里两个 fixture 都是这样产出的：
//
//	testdata/wwwroot/wazy/render.wasm        wasip1 + c-shared（只导入 wasi_snapshot_preview1）
//	testdata/wwwroot/wazy/render_wasip2.wasm 上面的 wasip2-core（导入 wasi:*@0.2.12）
//
// 宿主（wazy 后端）：
//
//	w := &vweb_dynamic.Wazy{RootAsFirstArg: true}
//	w.SetPath(".", "render.wasm")
//	if err := w.ParseFile("render.wasm"); err != nil { ... }
//	defer w.Close()
//	w.Execute("Main", os.Stdout, point) // point 作为 root，guest 用 tf_root_handle() 取
//
// # 与 wazero 后端的关系
//
// guest 侧 ABI 完全相同：入口函数签名、env 模块的 tf_* 语义、Canonical ABI
// 的 (ptr,len) 约定都一致，因此同一份 .wasm 可以同时跑在 Wazero 和 Wazy 上。
// 完整 ABI 参考见 ../wazero/general.go，本文件只演示最小可用集合：
//
//	tf_protocol_version / tf_lookup / tf_call / tf_drop
//	tf_stringify / tf_stringify_json / tf_last_error
//	tf_root_handle / tf_root_get_path / tf_root_set_path / tf_root_call
//	tf_root_json / tf_root_i64   ← 批量取数（一次调用拿整段，见 renderBatch）
//
// 宿主侧的差异（guest 无感）：
//   - wazy 没有 WithCloseOnContextDone：任何 guest 循环都能被请求 ctx 打断；
//   - 两侧都会在实例化时关闭「自动调用 _start」，_start 只显式执行一次；
//   - 可选 Wazy.Interpreter = true，强制走解释器引擎（调试/对比用）。
//
// # 返回体（body）的约定
//
//  1. //go:wasmexport 只允许**一个**返回值（Go 1.24+ 与 TinyGo 0.45+ 都如此），
//     所以入口返回的是「指向 (ptr,len) 描述符的指针」，宿主按 Canonical ABI
//     在该地址读 (ptr,len)（见 exportBody）；
//  2. ptr 必须指向**包级变量**（var output []byte / outDesc），否则 render 返回后
//     被 GC 回收，宿主在 fn.Call 返回后读到脏数据；
//  3. 描述符 len 为 0 表示空 body（宿主不会写 out）。
//
// 注意：本文件是**示例**，仓库测试不依赖 TinyGo 产物；env 桥的最小端到端覆盖由
// 手写 fixture 完成（见根目录 envchain_test.go），无需 TinyGo/Binaryen 即可跑。
// 若用上面的命令编出 testdata/wwwroot/wazy/render.wasm，realguest_test.go 会自动
// 启用真实 guest 的 e2e（含 tf_root_* 与就地改字段）；文件缺失时跳过。
//
// # 组件（component）形态
//
// 同一个模板也可以用组件形态实现：契约见 wit/vweb-dynamic.wit（WIT 级别接口
// vweb:dynamic/env + world template 的 export render），示例源码是 WAT：
// testdata/wwwroot/wazy/template.wat，构建：
//
//	wasm-tools component embed wit -w template testdata/wwwroot/wazy/template.wat -o embedded.wasm
//	wasm-tools component new embedded.wasm -o testdata/wwwroot/wazy/template.wasm
//
// 组件只有 Wazy 支持（Wazero 会在 Parse 阶段报错），且入口签名由 WIT 决定：
// render(root: u64) -> string（或 world template-noarg 的 render() -> string）。
package main

import (
	"encoding/json"
	"errors"
	"strconv"
	"unsafe"
)

// ===========================================================================
// 1. host 导出符号（模块名固定为 "env"）
// ===========================================================================

//go:wasmimport env tf_protocol_version
func tfProtocolVersion() int32

//go:wasmimport env tf_lookup
func tfLookup(namePtr, nameLen uint32) uint64

//go:wasmimport env tf_call
func tfCall(fnHandle uint64, argsPtr, argsLen uint32) uint64

//go:wasmimport env tf_drop
func tfDrop(handle uint64)

//go:wasmimport env tf_stringify
func tfStringify(handle uint64, outPtr, outCap uint32) uint32

//go:wasmimport env tf_stringify_json
func tfStringifyJSON(handle uint64, outPtr, outCap uint32) uint32

//go:wasmimport env tf_last_error
func tfLastError(outPtr, outCap uint32) uint32

//go:wasmimport env tf_root_handle
func tfRootHandle() uint64

//go:wasmimport env tf_root_get_path
func tfRootGetPath(rootHandle uint64, pathPtr, pathLen uint32) uint64

//go:wasmimport env tf_root_len
func tfRootLen(rootHandle uint64, pathPtr, pathLen uint32) int32

//go:wasmimport env tf_root_set_path
func tfRootSetPath(rootHandle uint64, pathPtr, pathLen, valPtr, valLen uint32) int32

//go:wasmimport env tf_root_call
func tfRootCall(rootHandle uint64, methodPtr, methodLen, argsPtr, argsLen uint32) uint64

// ---- 批量取数（一次调用拿整段，替代逐项 tf_root_get）----

//go:wasmimport env tf_root_json
func tfRootJSON(rootHandle uint64, pathPtr, pathLen, outPtr, outCap uint32) int32

//go:wasmimport env tf_root_i64
func tfRootI64(rootHandle uint64, pathPtr, pathLen, outPtr, outCap uint32) int32

// ===========================================================================
// 2. 基础 helper
// ===========================================================================

// ptrOf 取切片首字节地址，作为 Canonical ABI 的 ptr。
func ptrOf(b []byte) uint32 {
	if len(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

// bytesOf 把 (ptr, len) 还原成切片（不做拷贝，仅用于只读场景）。
func bytesOf(ptr, size uint32) []byte {
	if ptr == 0 || size == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), size)
}

// lastError 读取宿主记录的最近一次错误。
// 返回 nil 表示无错误；0xFFFFFFFF 表示宿主写失败（不可恢复）。
func lastError() error {
	buf := make([]byte, 256)
	n := tfLastError(ptrOf(buf), uint32(len(buf)))
	switch {
	case n == 0:
		return nil
	case n == 0xFFFFFFFF:
		return errors.New("tf_last_error: host write failed")
	case int(n) > len(buf):
		buf = make([]byte, n)
		n = tfLastError(ptrOf(buf), uint32(len(buf)))
	}
	return errors.New(string(buf[:n]))
}

// lookup 按名字取 TemplateFunc 句柄（宿主侧按 module 缓存，重复调用很便宜）。
func lookup(name string) (uint64, error) {
	b := []byte(name)
	h := tfLookup(ptrOf(b), uint32(len(b)))
	if h == 0 {
		if err := lastError(); err != nil {
			return 0, err
		}
		return 0, errors.New("tf_lookup: nil handle")
	}
	return h, nil
}

// call 调 TemplateFunc，参数按 JSON 数组传入（Canonical ABI 的 tuple 语义）。
func call(fn uint64, args ...any) (uint64, error) {
	var raw []byte
	if len(args) > 0 {
		var err error
		if raw, err = json.Marshal(args); err != nil {
			return 0, err
		}
	}
	h := tfCall(fn, ptrOf(raw), uint32(len(raw)))
	if h == 0 {
		if err := lastError(); err != nil {
			return 0, err
		}
		return 0, errors.New("tf_call: nil handle")
	}
	return h, nil
}

// stringify 把句柄渲染成字符串（语义等同 text/template 的默认输出）。
func stringify(h uint64) (string, error) {
	n := tfStringify(h, 0, 0) // 先问长度
	if n == 0 {
		if err := lastError(); err != nil {
			return "", err
		}
		return "", nil
	}
	buf := make([]byte, n)
	if ret := tfStringify(h, ptrOf(buf), n); ret > n {
		// 长度在两次调用之间变化（并发场景），按新长度重试一次。
		buf = make([]byte, ret)
		ret = tfStringify(h, ptrOf(buf), ret)
		buf = buf[:ret]
	}
	return string(buf), nil
}

// stringifyJSON 把句柄序列化成 JSON 字节串。
func stringifyJSON(h uint64) ([]byte, error) {
	n := tfStringifyJSON(h, 0, 0)
	if n == 0 {
		if err := lastError(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	buf := make([]byte, n)
	if ret := tfStringifyJSON(h, ptrOf(buf), n); ret > n {
		buf = make([]byte, ret)
		ret = tfStringifyJSON(h, ptrOf(buf), ret)
		buf = buf[:ret]
	}
	return buf, nil
}

// callString 是「调 TemplateFunc 并渲染成字符串」的便捷封装。
func callString(name string, args ...any) (string, error) {
	fn, err := lookup(name)
	if err != nil {
		return "", err
	}
	defer tfDrop(fn)
	res, err := call(fn, args...)
	if err != nil {
		return "", err
	}
	defer tfDrop(res)
	return stringify(res)
}

// rootGetPath 按 "." 路径取 root 对象的字段（root 为 0 时返回错误）。
func rootGetPath(root uint64, path string) (uint64, error) {
	b := []byte(path)
	h := tfRootGetPath(root, ptrOf(b), uint32(len(b)))
	if h == 0 {
		if err := lastError(); err != nil {
			return 0, err
		}
		return 0, errors.New("tf_root_get_path: nil handle")
	}
	return h, nil
}

// rootSetPath 按 "." 路径写 root 对象的字段，值走 JSON。
// 注意：root 必须是宿主侧的指针（*T），否则 struct 字段不可寻址，宿主会返回错误。
func rootSetPath(root uint64, path string, val any) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	p := []byte(path)
	if rc := tfRootSetPath(root, ptrOf(p), uint32(len(p)), ptrOf(raw), uint32(len(raw))); rc != 0 {
		if err := lastError(); err != nil {
			return err
		}
		return errors.New("tf_root_set_path: failed")
	}
	return nil
}

// rootCall 调 root 对象的方法（宿主侧走反射，参数按 JSON 传入）。
func rootCall(root uint64, method string, args ...any) (uint64, error) {
	var raw []byte
	if len(args) > 0 {
		var err error
		if raw, err = json.Marshal(args); err != nil {
			return 0, err
		}
	}
	m := []byte(method)
	h := tfRootCall(root, ptrOf(m), uint32(len(m)), ptrOf(raw), uint32(len(raw)))
	if h == 0 {
		if err := lastError(); err != nil {
			return 0, err
		}
		return 0, errors.New("tf_root_call: nil handle")
	}
	return h, nil
}

// ---------------------------------------------------------------------------
// 批量取数 helper（tf_root_json / tf_root_i64）
//
// 逐项取值的成本是「每项 3 次宿主调用」：
//     tf_root_get(切片, i) → tf_stringify 探测 → tf_stringify 写入
// 256 项就是 768 次调用，而且每次都抢宿主 env 句柄表的全局锁，并行时会互相拖慢。
//
// 两个批量接口把「整段数据」压成**一次**调用：
//     tf_root_json  任意值 → JSON（宿主侧反射 + 序列化 + 写回，一步完成）
//     tf_root_i64   整数切片 → 连续 int64（零解析）
//
// 接收缓冲做成包级变量（高水位复用），第二次起就是一次调用。
// ---------------------------------------------------------------------------

var (
	batchJSONBuf []byte  // tf_root_json 的接收缓冲
	batchI64Buf  []int64 // tf_root_i64 的接收缓冲
)

// ptrOfI64 取 []int64 首元素地址，作为 Canonical ABI 的 ptr。
func ptrOfI64(b []int64) uint32 {
	if len(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

// rootJSON 取 path 指向的整段值的 JSON（path 为空表示整个 root）。
//
// 写回语义与 tf_stringify_json 一致：outCap 不够时只返回需要的字节数，
// 这里按返回值扩容后重试一次。返回的切片指向包级缓冲，**只在下一次调用前有效**。
func rootJSON(root uint64, path string) ([]byte, error) {
	if root == 0 {
		return nil, errors.New("tf_root_json: no root")
	}
	pb := []byte(path)
	n := tfRootJSON(root, ptrOf(pb), uint32(len(pb)), ptrOf(batchJSONBuf), uint32(cap(batchJSONBuf)))
	if n == -1 {
		return nil, lastError()
	}
	if cap(batchJSONBuf) < int(n) {
		batchJSONBuf = make([]byte, n)
		n = tfRootJSON(root, ptrOf(pb), uint32(len(pb)), ptrOf(batchJSONBuf), uint32(len(batchJSONBuf)))
		if n == -1 {
			return nil, lastError()
		}
		if int(n) > cap(batchJSONBuf) {
			return nil, errors.New("tf_root_json: need more space")
		}
	}
	return batchJSONBuf[:n], nil
}

// rootI64 取 path 指向的整数切片，展开成 []int64（零解析）。
//
// 返回值是元素个数：count*8 字节已写进 batchI64Buf；容量不足时只回个数，
// 这里扩容后重试一次。返回的切片指向包级缓冲，只在下一次调用前有效。
func rootI64(root uint64, path string) ([]int64, error) {
	if root == 0 {
		return nil, errors.New("tf_root_i64: no root")
	}
	pb := []byte(path)
	n := tfRootI64(root, ptrOf(pb), uint32(len(pb)), ptrOfI64(batchI64Buf), uint32(cap(batchI64Buf)*8))
	if n == -1 {
		return nil, lastError()
	}
	if cap(batchI64Buf) < int(n) {
		batchI64Buf = make([]int64, n)
		n = tfRootI64(root, ptrOf(pb), uint32(len(pb)), ptrOfI64(batchI64Buf), uint32(len(batchI64Buf)*8))
		if n == -1 {
			return nil, lastError()
		}
		if int(n) > cap(batchI64Buf) {
			return nil, errors.New("tf_root_i64: need more space")
		}
	}
	return batchI64Buf[:n], nil
}

// ===========================================================================
// 3. 页面入口
// ===========================================================================

// output / outDesc 必须是包级变量：
//   - render 返回后若切片是局部的，会被 GC 回收，宿主在 fn.Call 返回后
//     才读内存，会拿到脏数据；
//   - outDesc 是返回给宿主的 (ptr,len) 描述符，同样不能是局部变量。
var (
	output  []byte
	outDesc [2]uint32
)

// exportBody 把 s 放进包级切片，并返回指向 (ptr,len) 描述符的指针。
//
// 为什么不是直接返回 (uint32, uint32)：
// //go:wasmexport 只允许**一个**返回值（Go 1.24+ 与 TinyGo 0.45+ 都如此）。
// 宿主侧 witgo 在「单个指针结果」时会按 Canonical ABI 读取该地址上的
// (ptr,len) 对（lowerString/lowerSlice），所以返回描述符地址即可。
func exportBody(s string) uint32 {
	output = []byte(s)
	outDesc[0] = ptrOf(output)
	outDesc[1] = uint32(len(output))
	return uint32(uintptr(unsafe.Pointer(&outDesc[0])))
}

// Main 是模板入口：返回 (ptr,len) 描述符地址，宿主解码成 []byte 写入 out。
//
//	root != 0 → 读 root 字段渲染（宿主 Execute("Main", out, point)）
//	root == 0 → 退化为调 TemplateFunc["Get"] 取标题
//
//go:wasmexport Main
func Main() uint32 {
	return exportBody(render())
}

// Protocol 演示标量返回值：宿主 Execute("Protocol", out) 时 body 为空，
// 需要标量结果请改用 tf_* 桥（本例仅演示导出可见性）。
//
//go:wasmexport Protocol
func Protocol() int32 {
	return tfProtocolVersion()
}

// Echo 演示「扁平参数 + 返回 body」：宿主侧
//
//	w.Execute("Echo", &out, []byte("hi")) // []byte 会被扁平化成 (ptr,len)
//
// 入参是两个 i32（ptr,len），出参是描述符地址（见 exportBody）。
//
//go:wasmexport Echo
func Echo(ptr, size uint32) uint32 {
	return exportBody("echo: " + string(bytesOf(ptr, size)))
}

// MainBatch 是批量取数的入口：一次调用拿整段列表，替代逐项 tf_root_get。
//
//	w.Execute("MainBatch", out, page)   // page 里要有 Items []int
//
//go:wasmexport MainBatch
func MainBatch() uint32 {
	return exportBody(renderBatch())
}

// main 是 wasi target 要求的空函数（host 不直接调用它）。
func main() {}

// ===========================================================================
// 4. 渲染逻辑
// ===========================================================================

// render 演示三条典型路径：root 字段渲染 / 改 root 字段 / TemplateFunc 兜底。
func render() string {
	if tfProtocolVersion() != 1 {
		return "<h1>unsupported protocol</h1>"
	}

	root := tfRootHandle()
	if root == 0 {
		// 无 root：走 TemplateFunc（宿主需注册 Get / Len 等）。
		title, err := callString("Get", "Title")
		if err != nil {
			return "<h1>error: " + err.Error() + "</h1>"
		}
		return "<h1>" + title + "</h1>"
	}

	// 有 root：按 "." 路径直接读字段，不需要宿主注册任何 TemplateFunc。
	title := rootString(root, "Title")
	items := rootLen(root, "Items")

	// 写字段：改的是宿主侧的对象（root 必须是指针）。
	_ = rootSetPath(root, "Meta.lang", "zh-CN")
	_ = rootSetPath(root, "Tags.0", "first")
	// 调方法：宿主侧 func (p *Page) SetTitle(s string)
	if h, err := rootCall(root, "SetTitle", "from-wazy"); err == nil {
		tfDrop(h)
	}

	return "<h1>" + title + "</h1><p>items: " + strconv.Itoa(items) + "</p>"
}

// renderBatch 演示**批量取数**：一次调用拿整段，替代逐项 tf_root_get。
//
// 适合列表/表格页面：256 项从「768 次宿主调用」降到「1 次」（缓冲命中后）。
//   - rootI64 ：整数切片 → []int64，零解析（本例用它）
//   - rootJSON：任意结构 → JSON，guest 里 json.Unmarshal
//
// 实测（256 项）：逐项 ~5.8 µs/项 → 批量 ~1.6 µs/项（JSON）/ 0.7 µs/项（i64）。
func renderBatch() string {
	if tfProtocolVersion() != 1 {
		return "<h1>unsupported protocol</h1>"
	}
	root := tfRootHandle()
	if root == 0 {
		return "<h1>no root</h1>"
	}

	title := rootString(root, "Title") // 标量：逐项接口最省事
	items, err := rootI64(root, "Items")
	if err != nil {
		return "<h1>error: " + err.Error() + "</h1>"
	}

	out := make([]byte, 0, 256)
	out = append(out, "<h1>"...)
	out = append(out, title...)
	out = append(out, "</h1><ul>"...)
	for _, v := range items {
		out = append(out, "<li>"...)
		out = strconv.AppendInt(out, v, 10)
		out = append(out, "</li>"...)
	}
	out = append(out, "</ul>"...)

	// 需要结构体列表时走 JSON 版：
	//   raw, err := rootJSON(root, "Order.Items")
	//   var pts []Point; json.Unmarshal(raw, &pts)
	return string(out)
}

// rootString 读 root 的字符串字段（取不到时返回空串）。
func rootString(root uint64, path string) string {
	h, err := rootGetPath(root, path)
	if err != nil {
		return ""
	}
	defer tfDrop(h)
	s, err := stringify(h)
	if err != nil {
		return ""
	}
	return s
}

// rootLen 读 root 字段的长度（map/slice/array/string），失败返回 0。
func rootLen(root uint64, path string) int {
	p := []byte(path)
	n := tfRootLen(root, ptrOf(p), uint32(len(p)))
	if n < 0 {
		return 0
	}
	return int(n)
}

// ===========================================================================
// 5. 宿主侧完整示例（host.go，不属于本 wasm）
// ===========================================================================
//
//	package main
//
//	import (
//	    "bytes"
//	    "fmt"
//	    "os"
//
//	    "github.com/456vv/x/vweb_dynamic"
//	)
//
//	type User struct {
//	    Name string `json:"name"`
//	    Age  int    `json:"age"`
//	}
//
//	type Page struct {
//	    Title string         `json:"title"`
//	    Items []int          `json:"items"`
//	    Meta  map[string]any `json:"meta"`
//	    Tags  []string       `json:"tags"`
//	    User  User           `json:"user"`
//	}
//
//	// SetTitle 供 guest 的 tfRootCall(root, "SetTitle", "...") 调用。
//	// 必须是指针接收者，否则改不到 p。
//	func (p *Page) SetTitle(s string) { p.Title = s }
//
//	func main() {
//	    w := &vweb_dynamic.Wazy{
//	        RootAsFirstArg: true,  // in[0] 只作 root，不传给入口
//	        Interpreter:    false, // true → 强制解释器引擎
//	    }
//	    w.SetPath(".", "render.wasm")
//	    if err := w.ParseFile("render.wasm"); err != nil {
//	        fmt.Fprintf(os.Stderr, "parse: %v\n", err)
//	        os.Exit(1)
//	    }
//	    defer w.Close()
//
//	    root := &Page{Title: "<Hello>", Items: []int{1, 2, 3}, Meta: map[string]any{"lang": "en"}, Tags: []string{"a", "b"}}
//
//	    var out bytes.Buffer
//	    if err := w.Execute("Main", &out, root); err != nil {
//	        fmt.Fprintf(os.Stderr, "execute: %v\n", err)
//	        os.Exit(1)
//	    }
//	    fmt.Println(out.String())
//	    // <h1><Hello></h1><p>items: 3</p>
//
//	    // guest 改过的字段（rootSetPath / rootCall 的效果）
//	    fmt.Printf("Title=%q Meta=%v Tags=%v\n", root.Title, root.Meta, root.Tags)
//	    // Title="from-wazy" Meta=map[lang:zh-CN] Tags=[first b]
//
//	    // 扁平参数入口
//	    out.Reset()
//	    if err := w.Execute("Echo", &out, []byte("hi")); err != nil {
//	        fmt.Fprintf(os.Stderr, "echo: %v\n", err)
//	        os.Exit(1)
//	    }
//	    fmt.Println(out.String()) // echo: hi
//	}
//
// ===========================================================================
// 6. 注意事项
// ===========================================================================
//
//  1. root 必须是指针
//     - 传 Page（值）时 tf_root_set_path 会在 struct 值上失败
//       （"not settable（root 不可寻址？改用 *T 作 root）"）；
//     - 传 *Page 时字段可寻址，tf_root_call 也能命中指针接收者方法。
//
//  2. 句柄生命周期
//     - tf_lookup / tf_call / tf_root_* 返回的句柄由宿主在入口返回后统一回收
//       （releaseModule），guest 的 tf_drop 只是提前释放、降低峰值内存；
//     - 因此 defer tfDrop(h) 是推荐写法，但漏掉不会泄漏。
//
//  3. 返回体必须落在包级变量里（见 var output），否则会被 GC 回收。
//
//  4. 入口名推导
//     - Execute 传空名字时，宿主用 entryname() 从文件名推导：
//       render.wasm → "Render"，index.wasm → "Main"；
//     - 建议总是显式传入口名，避免依赖文件名。
//
//  5. 与 wazero 后端的切换
//     - 宿主侧只需把 &vweb_dynamic.Wazero{...} 换成 &vweb_dynamic.Wazy{...}，
//       guest .wasm 不用重新编译；
//     - 唯一功能差异：Wazy 暂不支持 wasi:io / filesystem / http / sockets 等
//       WASIp2 组件导入（用到这些能力的 guest 仍需跑在 Wazero 上）。
//
//  6. 批量取数（性能）
//     - 逐项 tf_root_get 的成本是「每项 3 次宿主调用 + 3 次全局锁」，256 项 = 768 次；
//       并行时所有 goroutine 抢同一把 envHandleTable.mu，加速比会掉到 0.4~0.7×。
//     - 列表/表格一律用批量接口：
//           tf_root_json  任意结构 → JSON（1 次调用，guest 里 json.Unmarshal）
//           tf_root_i64   整数切片 → []int64（1 次调用，零解析）
//       实测 256 项：5.8 µs/项 → 1.6 µs/项（json）/ 0.7 µs/项（i64）。
//     - 接收缓冲请做成包级变量（本文件 batchJSONBuf / batchI64Buf），
//       第一次探测后即可稳定一次调用。
//     - 两种形态都有这两个接口：core module 走 env 裸导入（tf_root_json /
//       tf_root_i64），component 走 WIT（tf-root-json / tf-root-i64，
//       见 wit/vweb-dynamic.wit 与 testdata/wwwroot/wazy/template-batch.wat）。
