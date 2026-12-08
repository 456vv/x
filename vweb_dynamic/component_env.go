package vweb_dynamic

// 本文件是 **组件（component）形态** 的 env 桥：把 vweb:dynamic/env 的 10 个 WIT
// 函数注册成 component 导入。
//
// 与 core 形态（envbridge.go + wazy_env.go）的关系：
//   - 句柄表、TemplateFunc 反射调用、JSON 参数、tf_root_* 路径读写等**逻辑完全复用**
//     envbridge.go 里的 helper；
//   - 差别只在“取值方式”：组件里参数/返回值都是 Go 值（Canonical ABI 由 wazy 的
//     component 引擎升降级），因此这里完全没有 guest 内存/stack 代码。
//
// 契约见 wit/vweb-dynamic.wit。

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/samyfodil/wazy/component"
)

// componentEnvInterface 是 WIT 里 env 接口在组件中的导入名（含包版本）。
const componentEnvInterface = "vweb:dynamic/env@0.1.0"

// componentCallCtx 表示「一次组件 Execute」的状态：
// 句柄表、当前 root 句柄，以及 envHandleTable 的 per-call 键。
type componentCallCtx struct {
	table *envHandleTable
	root  uint64
	key   any
}

func newComponentCallCtx() *componentCallCtx {
	c := &componentCallCtx{table: newEnvHandleTable()}
	c.key = c // 组件下每次 Execute 只有一个实例，用它自己当键即可
	return c
}

// release 回收本次调用创建的所有句柄。
func (c *componentCallCtx) release() {
	if c.table != nil {
		c.table.releaseModule(c.key)
		c.table.clear()
	}
	c.root = 0
}

var (
	compDescU32       = component.PrimitiveDesc{Prim: "u32"}
	compDescU64       = component.PrimitiveDesc{Prim: "u64"}
	compDescString    = component.PrimitiveDesc{Prim: "string"}
	compDescResultStr = component.ResultDesc{Err: &component.TypeRef{Primitive: "string"}}
	// compDescListS64 是 list<s64>：tf-root-i64 的返回值。
	compDescListS64 = component.ListDesc{Element: component.Prim("s64")}
)

// componentU64 把组件值安全的转成 u64 句柄。
func componentU64(v component.Value) uint64 {
	switch x := v.(type) {
	case uint64:
		return x
	case uint32:
		return uint64(x)
	case int64:
		return uint64(x)
	case int32:
		return uint64(x)
	}
	return 0
}

// componentEnvOptions 返回注册 vweb:dynamic/env 全部函数所需的 Option。
func componentEnvOptions(c *componentCallCtx) []component.Option {
	imp := func(name string, fn component.HostFunc, params, results []component.TypeDesc) component.Option {
		return component.WithImport(componentEnvInterface, name, fn, params, results)
	}

	return []component.Option{
		// tf-protocol-version() -> u32
		imp("tf-protocol-version",
			func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{uint32(1)}, nil
			}, nil, []component.TypeDesc{compDescU32}),

		// tf-lookup(name: string) -> u64
		imp("tf-lookup",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				name, _ := args[0].(string)
				if name == "" {
					return []component.Value{uint64(0)}, nil
				}
				fn, ok := TemplateFunc[name]
				if !ok || fn == nil {
					return []component.Value{uint64(0)}, nil
				}
				return []component.Value{c.table.putFor(c.key, fn)}, nil
			}, []component.TypeDesc{compDescString}, []component.TypeDesc{compDescU64}),

		// tf-call(handle: u64, args: string) -> u64
		// 语义与 core 形态的 tf_call 一致：args 是 JSON 数组，返回值恒为 []any 句柄。
		imp("tf-call",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				fnObj, ok := c.table.get(componentU64(args[0]))
				if !ok {
					return []component.Value{uint64(0)}, nil
				}
				fv := reflect.ValueOf(fnObj)
				if fv.Kind() != reflect.Func {
					return nil, fmt.Errorf("tf-call: handle is not a func (got %T)", fnObj)
				}
				raw, _ := args[1].(string)
				var jsonArgs []any
				if raw != "" {
					if err := json.Unmarshal([]byte(raw), &jsonArgs); err != nil {
						return nil, fmt.Errorf("tf-call: json args: %w", err)
					}
				}
				in, err := componentCallArgs(fv.Type(), jsonArgs)
				if err != nil {
					return nil, err
				}
				var out []reflect.Value
				func() {
					defer func() {
						if rec := recover(); rec != nil {
							err = fmt.Errorf("template func panic: %v", rec)
						}
					}()
					out = fv.Call(in)
				}()
				if err != nil {
					return nil, err
				}
				pack := make([]any, len(out))
				for i := range out {
					if out[i].IsValid() && out[i].CanInterface() {
						pack[i] = out[i].Interface()
					}
				}
				return []component.Value{c.table.putFor(c.key, pack)}, nil
			}, []component.TypeDesc{compDescU64, compDescString}, []component.TypeDesc{compDescU64}),

		// tf-stringify(handle: u64) -> string
		imp("tf-stringify",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				v, ok := c.table.get(componentU64(args[0]))
				if !ok {
					return []component.Value{""}, nil
				}
				return []component.Value{valueToDisplayString(unwrapResultPack(v))}, nil
			}, []component.TypeDesc{compDescU64}, []component.TypeDesc{compDescString}),

		// tf-root-handle() -> u64
		imp("tf-root-handle",
			func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{c.root}, nil
			}, nil, []component.TypeDesc{compDescU64}),

		// tf-root-get-path(root: u64, path: string) -> u64
		imp("tf-root-get-path",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				obj, ok := c.table.get(componentU64(args[0]))
				if !ok {
					return []component.Value{uint64(0)}, nil
				}
				path, _ := args[1].(string)
				val, err := getByPath(obj, path)
				if err != nil {
					return []component.Value{uint64(0)}, nil
				}
				return []component.Value{c.table.putFor(c.key, val)}, nil
			}, []component.TypeDesc{compDescU64, compDescString}, []component.TypeDesc{compDescU64}),

		// tf-root-set-path(root: u64, path: string, val: string) -> result<_, string>
		imp("tf-root-set-path",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				fail := func(msg string) ([]component.Value, error) {
					return []component.Value{component.ResultValue{IsErr: true, Payload: msg}}, nil
				}
				obj, ok := c.table.get(componentU64(args[0]))
				if !ok {
					return fail("invalid root handle")
				}
				path, _ := args[1].(string)
				raw, _ := args[2].(string)
				var val any
				if err := json.Unmarshal([]byte(raw), &val); err != nil {
					return fail("json val: " + err.Error())
				}
				if err := setByPath(obj, path, val); err != nil {
					return fail(err.Error())
				}
				return []component.Value{component.ResultValue{}}, nil
			}, []component.TypeDesc{compDescU64, compDescString, compDescString},
			[]component.TypeDesc{compDescResultStr}),

		// tf-drop(handle: u64)
		imp("tf-drop",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				c.table.drop(componentU64(args[0]))
				return nil, nil
			}, []component.TypeDesc{compDescU64}, nil),

		// ---- 批量取数（与 core 形态的 tf_root_json / tf_root_i64 一一对应）----

		// tf-root-json(root: u64, path: string) -> string
		imp("tf-root-json", componentRootJSON(c),
			[]component.TypeDesc{compDescU64, compDescString},
			[]component.TypeDesc{compDescString}),

		// tf-root-i64(root: u64, path: string) -> list<s64>
		imp("tf-root-i64", componentRootI64(c),
			[]component.TypeDesc{compDescU64, compDescString},
			[]component.TypeDesc{compDescListS64}),
	}
}

// componentRootJSON 实现 tf-root-json：一次调用完成「按路径取值 + 序列化成 JSON」。
// 出错时返回空串（组件形态没有 tf-last-error，调用方按空串判失败即可）。
func componentRootJSON(c *componentCallCtx) component.HostFunc {
	return func(_ context.Context, args []component.Value) ([]component.Value, error) {
		obj, ok := c.table.get(componentU64(args[0]))
		if !ok {
			return []component.Value{""}, nil
		}
		path, _ := args[1].(string)
		val := obj
		if path != "" {
			v, err := getByPath(obj, path)
			if err != nil {
				return []component.Value{""}, nil
			}
			val = v
		}
		raw, ok := valueToJSON(val)
		if !ok {
			return []component.Value{""}, nil
		}
		return []component.Value{string(raw)}, nil
	}
}

// componentRootI64 实现 tf-root-i64：整数切片直接展开成 list<s64>（Canonical ABI
// 由 wazy 负责），元素不是整数时返回空列表——与 core 形态的 -1 同义：取不到。
func componentRootI64(c *componentCallCtx) component.HostFunc {
	return func(_ context.Context, args []component.Value) ([]component.Value, error) {
		obj, ok := c.table.get(componentU64(args[0]))
		if !ok {
			return []component.Value{[]int64{}}, nil
		}
		path, _ := args[1].(string)
		val := obj
		if path != "" {
			v, err := getByPath(obj, path)
			if err != nil {
				return []component.Value{[]int64{}}, nil
			}
			val = v
		}
		nums, err := integerSliceToInt64(val)
		if err != nil {
			return []component.Value{[]int64{}}, nil
		}
		return []component.Value{nums}, nil
	}
}

// componentCallArgs 把 JSON 参数转成目标函数的实参列表（与 core 形态的 tf_call 对齐）。
func componentCallArgs(ft reflect.Type, jsonArgs []any) ([]reflect.Value, error) {
	nFixed := ft.NumIn()
	if ft.IsVariadic() {
		nFixed--
	}
	if len(jsonArgs) < nFixed {
		return nil, fmt.Errorf("tf-call: too few args: got %d, want >= %d", len(jsonArgs), nFixed)
	}
	if !ft.IsVariadic() && len(jsonArgs) != ft.NumIn() {
		return nil, fmt.Errorf("tf-call: arg count: got %d, want %d", len(jsonArgs), ft.NumIn())
	}
	in := make([]reflect.Value, 0, len(jsonArgs))
	for i := 0; i < nFixed; i++ {
		v, err := convertJSONArg(jsonArgs[i], ft.In(i))
		if err != nil {
			return nil, fmt.Errorf("tf-call: arg %d: %w", i, err)
		}
		in = append(in, v)
	}
	if ft.IsVariadic() {
		elemT := ft.In(nFixed).Elem()
		tail := reflect.MakeSlice(ft.In(nFixed), 0, len(jsonArgs)-nFixed)
		for i := nFixed; i < len(jsonArgs); i++ {
			v, err := convertJSONArg(jsonArgs[i], elemT)
			if err != nil {
				return nil, fmt.Errorf("tf-call: arg %d: %w", i, err)
			}
			tail = reflect.Append(tail, v)
		}
		in = append(in, tail)
	}
	return in, nil
}
