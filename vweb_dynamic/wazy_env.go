package vweb_dynamic

// wazy 侧的 env 桥适配层。
// 逻辑全部在 envbridge.go（运行时无关），这里只负责：
//  1. 把 wazy 的 api.Module/api.Memory 适配成 envHandler 的入参；
//  2. 向 HostModuleBuilder 声明每个导入的 Canonical ABI 签名。
//
// 与 wazero_env.go 一一对应，改动 env 语义时只改 envbridge.go。

import (
	"context"

	"github.com/samyfodil/wazy"
	"github.com/samyfodil/wazy/api"
)

// registerWazyEnvTemplateAPI 在 builder（通常为 "env"）上导出句柄式 TemplateFunc 桥。
// 关键约定见 envbridge.go 中每个 envTF* 的注释。
//
// 与 wazero 版本的差异仅在类型：wazy 没有 WithFunc，host 函数统一走
// WithGoModuleFunction / HostFuncN / HostProcN；这里用 WithGoModuleFunction，
// 与 envbridge 的 stack 语义完全对齐。
func registerWazyEnvTemplateAPI(builder wazy.HostModuleBuilder, table *envHandleTable) {
	const (
		i32 = api.ValueTypeI32
		i64 = api.ValueTypeI64
	)

	// bind 把与运行时无关的 envHandler 适配成 wazy 的 host function。
	// 模块未导出内存时 mem 为 nil，envbridge 内的读写会返回明确错误。
	bind := func(h envHandler) api.GoModuleFunc {
		return func(_ context.Context, mod api.Module, stack []uint64) {
			var mem guestMemory
			if mod != nil {
				mem = mod.Memory()
			}
			h(mod, mem, table, stack)
		}
	}

	// tf_protocol_version() -> i32
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFProtocolVersion), nil, []api.ValueType{i32}).
		Export("tf_protocol_version")

	// tf_lookup(name_ptr, name_len) -> handle
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFLookup), []api.ValueType{i32, i32}, []api.ValueType{i64}).
		Export("tf_lookup")

	// tf_call(fn_handle, args_ptr, args_len) -> result_handle
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFCall), []api.ValueType{i64, i32, i32}, []api.ValueType{i64}).
		Export("tf_call")

	// tf_drop(handle)
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFDrop), []api.ValueType{i64}, nil).
		Export("tf_drop")

	// tf_stringify(handle, out_ptr, out_cap) -> nbytes
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFStringify), []api.ValueType{i64, i32, i32}, []api.ValueType{i32}).
		Export("tf_stringify")

	// tf_stringify_json(handle, out_ptr, out_cap) -> nbytes
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFStringifyJSON), []api.ValueType{i64, i32, i32}, []api.ValueType{i32}).
		Export("tf_stringify_json")

	// tf_last_error(out_ptr, out_cap) -> nbytes
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFLastError), []api.ValueType{i32, i32}, []api.ValueType{i32}).
		Export("tf_last_error")

	// tf_root_handle() -> handle
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootHandle), nil, []api.ValueType{i64}).
		Export("tf_root_handle")

	// tf_root_call(root_handle, method_ptr, method_len, args_ptr, args_len) -> result_handle
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootCall), []api.ValueType{i64, i32, i32, i32, i32}, []api.ValueType{i64}).
		Export("tf_root_call")

	// tf_root_get(root_handle, key_ptr, key_len) -> value_handle
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootGet), []api.ValueType{i64, i32, i32}, []api.ValueType{i64}).
		Export("tf_root_get")

	// tf_root_set(root_handle, key_ptr, key_len, val_ptr, val_len) -> i32
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootSet), []api.ValueType{i64, i32, i32, i32, i32}, []api.ValueType{i32}).
		Export("tf_root_set")

	// tf_root_has(root_handle, key_ptr, key_len) -> i32
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootHas), []api.ValueType{i64, i32, i32}, []api.ValueType{i32}).
		Export("tf_root_has")

	// tf_root_len(root_handle, key_ptr, key_len) -> i32
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootLen), []api.ValueType{i64, i32, i32}, []api.ValueType{i32}).
		Export("tf_root_len")

	// tf_root_get_path(root_handle, path_ptr, path_len) -> value_handle
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootGetPath), []api.ValueType{i64, i32, i32}, []api.ValueType{i64}).
		Export("tf_root_get_path")

	// tf_root_set_path(root_handle, path_ptr, path_len, val_ptr, val_len) -> i32
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootSetPath), []api.ValueType{i64, i32, i32, i32, i32}, []api.ValueType{i32}).
		Export("tf_root_set_path")

	// ---- 批量取数（一次调用拿整段，替代逐项 tf_root_get）----

	// tf_root_json(root_handle, path_ptr, path_len, out_ptr, out_cap) -> nbytes
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootJSON), []api.ValueType{i64, i32, i32, i32, i32}, []api.ValueType{i32}).
		Export("tf_root_json")

	// tf_root_i64(root_handle, path_ptr, path_len, out_ptr, out_cap) -> count
	builder.NewFunctionBuilder().
		WithGoModuleFunction(bind(envTFRootI64), []api.ValueType{i64, i32, i32, i32, i32}, []api.ValueType{i32}).
		Export("tf_root_i64")
}
