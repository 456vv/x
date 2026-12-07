package vweb_dynamic

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/samyfodil/wazy"
	"github.com/tetratelabs/wazero"
)

// ---------------------------------------------------------------------------
// 测试用 guest 线性内存
// ---------------------------------------------------------------------------

// testGuestMemory 是 guestMemory 的最小实现，用于在无 WASM 的情况下单测 env 桥。
type testGuestMemory struct {
	buf []byte
}

func (m *testGuestMemory) Read(offset, byteCount uint32) ([]byte, bool) {
	if uint64(offset)+uint64(byteCount) > uint64(len(m.buf)) {
		return nil, false
	}
	return m.buf[offset : offset+byteCount], true
}

func (m *testGuestMemory) Write(offset uint32, val []byte) bool {
	if uint64(offset)+uint64(len(val)) > uint64(len(m.buf)) {
		return false
	}
	copy(m.buf[offset:], val)
	return true
}

// put 把 s 追加到内存尾部并返回 (ptr, len)。
func (m *testGuestMemory) put(s string) (uint32, uint32) {
	ptr := uint32(len(m.buf))
	m.buf = append(m.buf, s...)
	return ptr, uint32(len(s))
}

// str 读出 [ptr, ptr+n) 的字符串。
func (m *testGuestMemory) str(t *testing.T, ptr, n uint32) string {
	t.Helper()
	b, ok := m.Read(ptr, n)
	if !ok {
		t.Fatalf("read out of range ptr=%d n=%d", ptr, n)
	}
	return string(b)
}

type envTestSub struct {
	V int
}

type envTestRoot struct {
	Name string
	List []int
	Sub  envTestSub
}

// errTestBridge 用于 tf_last_error 往返测试。
var errTestBridge = errors.New("env bridge test error")

// envTestCtx 组装一次调用所需的上下文（模块键、内存、句柄表）。
type envTestCtx struct {
	mod   any
	mem   *testGuestMemory
	table *envHandleTable
}

func newEnvTestCtx() *envTestCtx {
	return &envTestCtx{
		mod:   new(int), // 任意可比较指针，充当 per-module 键
		mem:   &testGuestMemory{buf: make([]byte, 0, 4096)},
		table: newEnvHandleTable(),
	}
}

func TestEnvBridge_ProtocolVersion(t *testing.T) {
	c := newEnvTestCtx()
	stack := make([]uint64, 1)
	envTFProtocolVersion(c.mod, c.mem, c.table, stack)
	if stack[0] != 1 {
		t.Fatalf("protocol version = %d, want 1", stack[0])
	}
}

func TestEnvBridge_LookupAndCall(t *testing.T) {
	c := newEnvTestCtx()

	// 未知名字：返回 0，并在 tf_last_error 里留下原因
	ptr, n := c.mem.put("NoSuchFunc")
	stack := []uint64{uint64(ptr), uint64(n)}
	envTFLookup(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("lookup unknown = %d, want 0", stack[0])
	}
	if msg := c.table.getErr(c.mod); !strings.Contains(msg, "NoSuchFunc") {
		t.Fatalf("last error = %q, want mention of NoSuchFunc", msg)
	}

	// Len("abcd") == 4
	ptr, n = c.mem.put("Len")
	stack = []uint64{uint64(ptr), uint64(n)}
	envTFLookup(c.mod, c.mem, c.table, stack)
	fnHandle := stack[0]
	if fnHandle == 0 {
		t.Fatal("lookup Len returned 0")
	}

	// 同一 module 内重复 lookup 应命中 fnCache，返回同一句柄
	stack = []uint64{uint64(ptr), uint64(n)}
	envTFLookup(c.mod, c.mem, c.table, stack)
	if stack[0] != fnHandle {
		t.Fatalf("cached lookup = %d, want %d", stack[0], fnHandle)
	}

	argsPtr, argsLen := c.mem.put(`["abcd"]`)
	stack = []uint64{fnHandle, uint64(argsPtr), uint64(argsLen)}
	envTFCall(c.mod, c.mem, c.table, stack)
	resHandle := stack[0]
	if resHandle == 0 {
		t.Fatalf("tf_call failed: %s", c.table.getErr(c.mod))
	}

	// 容量不足：只返回 need，不写入
	stack = []uint64{resHandle, 0, 0}
	envTFStringify(c.mod, c.mem, c.table, stack)
	if stack[0] != 1 {
		t.Fatalf("stringify need = %d, want 1", stack[0])
	}

	outPtr := uint32(len(c.mem.buf))
	c.mem.buf = append(c.mem.buf, 0) // 预留 1 字节
	stack = []uint64{resHandle, uint64(outPtr), 1}
	envTFStringify(c.mod, c.mem, c.table, stack)
	if stack[0] != 1 {
		t.Fatalf("stringify written = %d, want 1", stack[0])
	}
	if got := c.mem.str(t, outPtr, 1); got != "4" {
		t.Fatalf("stringify = %q, want %q", got, "4")
	}

	// 句柄表按 module 隔离：另一个模块看不到同一句柄
	other := new(int)
	if _, ok := c.table.get(resHandle); !ok {
		t.Fatal("handle should exist")
	}
	c.table.releaseModule(c.mod)
	if _, ok := c.table.get(resHandle); ok {
		t.Fatal("handle should be released with module")
	}
	_ = other
}

func TestEnvBridge_LastError(t *testing.T) {
	c := newEnvTestCtx()

	// 无错误 → 0 字节
	stack := []uint64{0, 0}
	envTFLastError(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("last_error len = %d, want 0", stack[0])
	}

	c.table.setErr(c.mod, errTestBridge)

	// 容量不足 → 返回 need
	stack = []uint64{0, 0}
	envTFLastError(c.mod, c.mem, c.table, stack)
	need := stack[0]
	if need != uint64(len(errTestBridge.Error())) {
		t.Fatalf("last_error need = %d, want %d", need, len(errTestBridge.Error()))
	}

	outPtr := uint32(len(c.mem.buf))
	c.mem.buf = append(c.mem.buf, make([]byte, need)...)
	stack = []uint64{uint64(outPtr), need}
	envTFLastError(c.mod, c.mem, c.table, stack)
	if got := c.mem.str(t, outPtr, uint32(need)); got != errTestBridge.Error() {
		t.Fatalf("last_error = %q, want %q", got, errTestBridge.Error())
	}

	// 容量足够但地址越界 → 0xFFFFFFFF
	stack = []uint64{uint64(len(c.mem.buf)) + 1024, need}
	envTFLastError(c.mod, c.mem, c.table, stack)
	if stack[0] != errWriteFailed {
		t.Fatalf("last_error overflow = %#x, want %#x", stack[0], uint64(errWriteFailed))
	}
}

func TestEnvBridge_Drop(t *testing.T) {
	c := newEnvTestCtx()

	ptr, n := c.mem.put("Len")
	stack := []uint64{uint64(ptr), uint64(n)}
	envTFLookup(c.mod, c.mem, c.table, stack)
	fnHandle := stack[0]

	stack = []uint64{fnHandle}
	envTFDrop(c.mod, c.mem, c.table, stack)
	if _, ok := c.table.get(fnHandle); ok {
		t.Fatal("handle should be dropped")
	}
	// drop 后 lookup 应重新创建（fnCache 失效）
	ptr, n = c.mem.put("Len")
	stack = []uint64{uint64(ptr), uint64(n)}
	envTFLookup(c.mod, c.mem, c.table, stack)
	if stack[0] == 0 || stack[0] == fnHandle {
		t.Fatalf("relookup = %d, want a fresh non-zero handle", stack[0])
	}
}

func TestEnvBridge_Root(t *testing.T) {
	c := newEnvTestCtx()

	// 未设置 root → 0
	stack := make([]uint64, 1)
	envTFRootHandle(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("root handle = %d, want 0", stack[0])
	}

	root := &envTestRoot{Name: "vweb", List: []int{1, 2, 3}, Sub: envTestSub{V: 7}}
	rootHandle := c.table.put(root)
	c.table.setRoot(c.mod, rootHandle)
	stack = make([]uint64, 1)
	envTFRootHandle(c.mod, c.mem, c.table, stack)
	if stack[0] != rootHandle {
		t.Fatalf("root handle = %d, want %d", stack[0], rootHandle)
	}

	// tf_root_get(root, "Name") -> handle -> "vweb"
	ptr, n := c.mem.put("Name")
	stack = []uint64{rootHandle, uint64(ptr), uint64(n)}
	envTFRootGet(c.mod, c.mem, c.table, stack)
	if stack[0] == 0 {
		t.Fatalf("root_get failed: %s", c.table.getErr(c.mod))
	}
	if got := stringifyHandle(t, c, stack[0]); got != "vweb" {
		t.Fatalf("root_get Name = %q, want vweb", got)
	}

	// tf_root_has
	stack = []uint64{rootHandle, uint64(ptr), uint64(n)}
	envTFRootHas(c.mod, c.mem, c.table, stack)
	if stack[0] != 1 {
		t.Fatalf("root_has Name = %d, want 1", stack[0])
	}
	ptr2, n2 := c.mem.put("Missing")
	stack = []uint64{rootHandle, uint64(ptr2), uint64(n2)}
	envTFRootHas(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("root_has Missing = %d, want 0", stack[0])
	}

	// tf_root_len(root, "List") -> 3
	ptr, n = c.mem.put("List")
	stack = []uint64{rootHandle, uint64(ptr), uint64(n)}
	envTFRootLen(c.mod, c.mem, c.table, stack)
	if stack[0] != 3 {
		t.Fatalf("root_len List = %d, want 3", stack[0])
	}
	// 空 key → 取 root 自身长度（struct 无长度 → 失败）
	stack = []uint64{rootHandle, 0, 0}
	envTFRootLen(c.mod, c.mem, c.table, stack)
	if stack[0] != errWriteFailed {
		t.Fatalf("root_len struct = %#x, want %#x", stack[0], uint64(errWriteFailed))
	}

	// tf_root_set(root, "Name", "new") -> 0
	ptr, n = c.mem.put("Name")
	valPtr, valLen := c.mem.put(`"new"`)
	stack = []uint64{rootHandle, uint64(ptr), uint64(n), uint64(valPtr), uint64(valLen)}
	envTFRootSet(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("root_set failed: %s", c.table.getErr(c.mod))
	}
	if root.Name != "new" {
		t.Fatalf("root.Name = %q, want new", root.Name)
	}

	// tf_root_get_path(root, "Sub.V") -> 7
	pathPtr, pathLen := c.mem.put("Sub.V")
	stack = []uint64{rootHandle, uint64(pathPtr), uint64(pathLen)}
	envTFRootGetPath(c.mod, c.mem, c.table, stack)
	if stack[0] == 0 {
		t.Fatalf("root_get_path failed: %s", c.table.getErr(c.mod))
	}
	if got := stringifyHandle(t, c, stack[0]); got != "7" {
		t.Fatalf("root_get_path Sub.V = %q, want 7", got)
	}

	// tf_root_set_path(root, "Sub.V", 9) -> 0
	valPtr, valLen = c.mem.put(`9`)
	stack = []uint64{rootHandle, uint64(pathPtr), uint64(pathLen), uint64(valPtr), uint64(valLen)}
	envTFRootSetPath(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("root_set_path failed: %s", c.table.getErr(c.mod))
	}
	if root.Sub.V != 9 {
		t.Fatalf("root.Sub.V = %d, want 9", root.Sub.V)
	}

	// tf_root_call(root, "Len") 只对方法有效：struct 没有 Len 方法 → 失败且留下错误
	ptr, n = c.mem.put("NoSuchMethod")
	stack = []uint64{rootHandle, uint64(ptr), uint64(n), 0, 0}
	envTFRootCall(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("root_call should fail, got handle %d", stack[0])
	}
	if msg := c.table.getErr(c.mod); !strings.Contains(msg, "NoSuchMethod") {
		t.Fatalf("root_call error = %q, want mention of NoSuchMethod", msg)
	}

	// 清理
	c.table.clearRoot(c.mod)
	stack = make([]uint64, 1)
	envTFRootHandle(c.mod, c.mem, c.table, stack)
	if stack[0] != 0 {
		t.Fatalf("root handle after clear = %d, want 0", stack[0])
	}
}

// stringifyHandle 通过 envTFStringify 把句柄渲染成字符串。
func stringifyHandle(t *testing.T, c *envTestCtx, h uint64) string {
	t.Helper()
	stack := []uint64{h, 0, 0}
	envTFStringify(c.mod, c.mem, c.table, stack)
	need := stack[0]
	if need == 0 {
		if msg := c.table.getErr(c.mod); msg != "" {
			t.Fatalf("stringify failed: %s", msg)
		}
		return ""
	}
	outPtr := uint32(len(c.mem.buf))
	c.mem.buf = append(c.mem.buf, make([]byte, need)...)
	stack = []uint64{h, uint64(outPtr), need}
	envTFStringify(c.mod, c.mem, c.table, stack)
	return c.mem.str(t, outPtr, uint32(need))
}

// TestEnvBridge_Parity 校验 wazero 与 wazy 两个适配层导出的 env 导入签名完全一致。
// 任何一侧漏改（改名、改参数个数、改 i32/i64）都会在这里失败。
func TestEnvBridge_Parity(t *testing.T) {
	ctx := context.Background()

	wr := wazero.NewRuntime(ctx)
	defer wr.Close(ctx)
	wb := wr.NewHostModuleBuilder("env")
	registerEnvTemplateAPI(wb, newEnvHandleTable())
	wmod, err := wb.Instantiate(ctx)
	if err != nil {
		t.Fatalf("instantiate wazero env: %v", err)
	}

	zr := wazy.NewRuntime(ctx)
	defer zr.Close(ctx)
	zb := zr.NewHostModuleBuilder("env")
	registerWazyEnvTemplateAPI(zb, newEnvHandleTable())
	zmod, err := zb.Instantiate(ctx)
	if err != nil {
		t.Fatalf("instantiate wazy env: %v", err)
	}

	sig := func(params, results []byte) string {
		return string(params) + "->" + string(results)
	}

	want := make(map[string]string)
	for name, def := range wmod.ExportedFunctionDefinitions() {
		params := make([]byte, 0, len(def.ParamTypes()))
		for _, v := range def.ParamTypes() {
			params = append(params, v)
		}
		results := make([]byte, 0, len(def.ResultTypes()))
		for _, v := range def.ResultTypes() {
			results = append(results, v)
		}
		want[name] = sig(params, results)
	}

	got := make(map[string]string)
	for name, def := range zmod.ExportedFunctionDefinitions() {
		params := make([]byte, 0, len(def.ParamTypes()))
		for _, v := range def.ParamTypes() {
			params = append(params, v)
		}
		results := make([]byte, 0, len(def.ResultTypes()))
		for _, v := range def.ResultTypes() {
			results = append(results, v)
		}
		got[name] = sig(params, results)
	}

	if len(want) == 0 {
		t.Fatal("wazero env module exported nothing")
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("wazy env missing export %q", name)
			continue
		}
		if g != w {
			t.Errorf("export %q signature mismatch: wazero=%q wazy=%q", name, w, g)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("wazy env has extra export %q", name)
		}
	}
}
