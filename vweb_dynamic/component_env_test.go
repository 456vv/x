package vweb_dynamic

// 组件形态 env 桥里「批量取数」两个函数的单测（不依赖 wasm-tools）：
// 直接调 componentRootJSON / componentRootI64，覆盖正常路径、空路径与取不到的情况。

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/samyfodil/wazy/component"
)

func Test_componentEnv_RootJSON(t *testing.T) {
	c := newComponentCallCtx()
	defer c.release()

	root := &envTestRoot{Name: "n", List: []int{1, 2, 3}, Sub: envTestSub{V: 7}}
	h := c.table.put(root)
	fn := componentRootJSON(c)
	ctx := context.Background()

	// 指定路径 → 该字段的 JSON
	vals, err := fn(ctx, []component.Value{h, "List"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := vals[0].(string), "[1,2,3]"; got != want {
		t.Fatalf("tf-root-json(List) = %q, want %q", got, want)
	}

	// 空路径 → 整个 root
	vals, _ = fn(ctx, []component.Value{h, ""})
	var whole map[string]any
	if err := json.Unmarshal([]byte(vals[0].(string)), &whole); err != nil {
		t.Fatalf("root json: %v", err)
	}
	if whole["Name"] != "n" {
		t.Fatalf("root json Name = %v, want n", whole["Name"])
	}

	// 坏路径 / 坏句柄 → 空串（组件形态没有 tf-last-error）
	vals, _ = fn(ctx, []component.Value{h, "Nope.X"})
	if vals[0].(string) != "" {
		t.Fatalf("bad path = %q, want empty", vals[0])
	}
	vals, _ = fn(ctx, []component.Value{uint64(12345), "List"})
	if vals[0].(string) != "" {
		t.Fatalf("bad handle = %q, want empty", vals[0])
	}
}

func Test_componentEnv_RootI64(t *testing.T) {
	c := newComponentCallCtx()
	defer c.release()

	root := &envTestRoot{Name: "n", List: []int{1, 2, 3}, Sub: envTestSub{V: 7}}
	h := c.table.put(root)
	fn := componentRootI64(c)
	ctx := context.Background()

	// 整数切片 → list<s64>
	vals, err := fn(ctx, []component.Value{h, "List"})
	if err != nil {
		t.Fatal(err)
	}
	nums, ok := vals[0].([]int64)
	if !ok {
		t.Fatalf("tf-root-i64 返回 %T, want []int64", vals[0])
	}
	if len(nums) != 3 || nums[0] != 1 || nums[1] != 2 || nums[2] != 3 {
		t.Fatalf("tf-root-i64 = %v, want [1 2 3]", nums)
	}

	// 非整数切片 → 空列表（与 core 形态的 -1 同义）
	root2 := map[string]any{"F": []float64{1.5, 2.5}}
	h2 := c.table.put(root2)
	vals, _ = fn(ctx, []component.Value{h2, "F"})
	if nums, _ := vals[0].([]int64); len(nums) != 0 {
		t.Fatalf("float slice = %v, want 空列表", nums)
	}

	// 非切片 → 空列表
	vals, _ = fn(ctx, []component.Value{h, "Sub"})
	if nums, _ := vals[0].([]int64); len(nums) != 0 {
		t.Fatalf("non-slice = %v, want 空列表", nums)
	}

	// 坏句柄 → 空列表
	vals, _ = fn(ctx, []component.Value{uint64(12345), "List"})
	if nums, _ := vals[0].([]int64); len(nums) != 0 {
		t.Fatalf("bad handle = %v, want 空列表", nums)
	}
}
