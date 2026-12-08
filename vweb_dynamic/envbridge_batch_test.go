package vweb_dynamic

// 批量取数接口（tf_root_json / tf_root_i64）的桥层单测：
// 不依赖 WASM，直接用 testGuestMemory 验证写回语义、类型检查与错误信息。

import (
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
)

// reserve 在 guest 内存尾部预留 n 字节，返回起始地址（模拟 guest 的接收缓冲）。
func (m *testGuestMemory) reserve(n int) uint32 {
	ptr := uint32(len(m.buf))
	m.buf = append(m.buf, make([]byte, n)...)
	return ptr
}

// rootJSON 调一次 tf_root_json，返回 (返回值, 写入区)。
func callRootJSON(c *envTestCtx, root uint64, path string, outPtr, outCap uint32) uint64 {
	p, n := c.mem.put(path)
	stack := []uint64{root, uint64(p), uint64(n), uint64(outPtr), uint64(outCap)}
	envTFRootJSON(c.mod, c.mem, c.table, stack)
	return stack[0]
}

// rootI64 调一次 tf_root_i64。
func callRootI64(c *envTestCtx, root uint64, path string, outPtr, outCap uint32) uint64 {
	p, n := c.mem.put(path)
	stack := []uint64{root, uint64(p), uint64(n), uint64(outPtr), uint64(outCap)}
	envTFRootI64(c.mod, c.mem, c.table, stack)
	return stack[0]
}

func TestEnvBridge_RootJSON(t *testing.T) {
	c := newEnvTestCtx()
	root := &envTestRoot{Name: "n", List: []int{1, 2, 3}, Sub: envTestSub{V: 7}}
	h := c.table.put(root)

	// 1) 空路径 = 整个 root
	need := callRootJSON(c, h, "", 0, 0)
	if need == errWriteFailed || need == 0 {
		t.Fatalf("probe = %d, err = %s", need, c.table.getErr(c.mod))
	}
	out := c.mem.reserve(int(need) + 1)
	if got := callRootJSON(c, h, "", out, uint32(need)); got != need {
		t.Fatalf("write = %d, want %d", got, need)
	}
	var whole map[string]any
	if err := json.Unmarshal(c.mem.buf[out:out+uint32(need)], &whole); err != nil {
		t.Fatalf("root json: %v", err)
	}
	if whole["Name"] != "n" {
		t.Fatalf("root json Name = %v, want n", whole["Name"])
	}

	// 2) 指定路径
	need = callRootJSON(c, h, "List", 0, 0)
	out = c.mem.reserve(int(need))
	if got := callRootJSON(c, h, "List", out, uint32(need)); got != need {
		t.Fatalf("write List = %d, want %d", got, need)
	}
	if s := string(c.mem.buf[out : out+uint32(need)]); s != "[1,2,3]" {
		t.Fatalf("List json = %q, want [1,2,3]", s)
	}

	// 3) 容量差 1 字节：不写入，只返回 need
	short := c.mem.reserve(int(need))
	if got := callRootJSON(c, h, "List", short, uint32(need)-1); got != need {
		t.Fatalf("short write = %d, want %d", got, need)
	}
	for _, b := range c.mem.buf[short : short+uint32(need)] {
		if b != 0 {
			t.Fatal("容量不足时不应该写入任何字节")
		}
	}

	// 4) 坏路径：errWriteFailed + 明确错误
	if got := callRootJSON(c, h, "Nope.X", 0, 0); got != errWriteFailed {
		t.Fatalf("bad path = %d, want errWriteFailed", got)
	}
	if msg := c.table.getErr(c.mod); !strings.Contains(msg, "Nope") {
		t.Fatalf("last error = %q, want mention of Nope", msg)
	}
}

func TestEnvBridge_RootI64(t *testing.T) {
	c := newEnvTestCtx()
	root := &envTestRoot{Name: "n", List: []int{1, 2, 3}, Sub: envTestSub{V: 7}}
	h := c.table.put(root)

	// 1) 探测：返回元素个数，不写入
	if got := callRootI64(c, h, "List", 0, 0); got != 3 {
		t.Fatalf("probe count = %d, want 3 (err=%s)", got, c.table.getErr(c.mod))
	}

	// 2) 写入：3 个 int64 小端
	out := c.mem.reserve(3 * 8)
	if got := callRootI64(c, h, "List", out, 3*8); got != 3 {
		t.Fatalf("write count = %d, want 3 (err=%s)", got, c.table.getErr(c.mod))
	}
	for i, want := range []int64{1, 2, 3} {
		got := int64(binary.LittleEndian.Uint64(c.mem.buf[out+uint32(i*8):]))
		if got != want {
			t.Fatalf("elem %d = %d, want %d", i, got, want)
		}
	}

	// 3) 容量差 1 字节：只回个数，不写
	short := c.mem.reserve(3 * 8)
	if got := callRootI64(c, h, "List", short, 3*8-1); got != 3 {
		t.Fatalf("short = %d, want 3", got)
	}
	for _, b := range c.mem.buf[short : short+3*8] {
		if b != 0 {
			t.Fatal("容量不足时不应该写入任何字节")
		}
	}

	// 4) 非切片：报错并提示改用 tf_root_json
	if got := callRootI64(c, h, "Sub", 0, 0); got != uint64(uint32(errWriteFailed)) {
		t.Fatalf("non-slice = %d, want errWriteFailed", got)
	}
	if msg := c.table.getErr(c.mod); !strings.Contains(msg, "not a slice") {
		t.Fatalf("last error = %q, want 'not a slice'", msg)
	}

	// 5) 浮点切片：报错并点名 tf_root_json
	root2 := map[string]any{"F": []float64{1.5, 2.5}}
	h2 := c.table.put(root2)
	if got := callRootI64(c, h2, "F", 0, 0); got != uint64(uint32(errWriteFailed)) {
		t.Fatalf("float slice = %d, want errWriteFailed", got)
	}
	if msg := c.table.getErr(c.mod); !strings.Contains(msg, "tf_root_json") {
		t.Fatalf("last error = %q, want mention of tf_root_json", msg)
	}

	// 6) 其它整数宽度 / 数组也能读，值按 int64 展开
	root3 := map[string]any{
		"U8":  []uint8{1, 255},
		"Arr": [2]int32{-1, 2},
	}
	h3 := c.table.put(root3)
	out = c.mem.reserve(2 * 8)
	if got := callRootI64(c, h3, "U8", out, 2*8); got != 2 {
		t.Fatalf("u8 count = %d, want 2 (err=%s)", got, c.table.getErr(c.mod))
	}
	if v := int64(binary.LittleEndian.Uint64(c.mem.buf[out+8:])); v != 255 {
		t.Fatalf("u8[1] = %d, want 255", v)
	}
	out = c.mem.reserve(2 * 8)
	if got := callRootI64(c, h3, "Arr", out, 2*8); got != 2 {
		t.Fatalf("array count = %d, want 2 (err=%s)", got, c.table.getErr(c.mod))
	}
	if v := int64(binary.LittleEndian.Uint64(c.mem.buf[out:])); v != -1 {
		t.Fatalf("arr[0] = %d, want -1", v)
	}

	// 7) 无效 root 句柄
	if got := callRootI64(c, 12345, "List", 0, 0); got != uint64(uint32(errWriteFailed)) {
		t.Fatalf("bad handle = %d, want errWriteFailed", got)
	}
}
