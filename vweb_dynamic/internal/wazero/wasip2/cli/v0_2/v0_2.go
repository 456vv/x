// Package v0_2 实现 wasi:cli@0.2.x 的**最小可用**子集，目标是让真实的
// wasip2 core module（如 TinyGo -target=wasip2 产物）能实例化并运行：
//
//	wasi:cli/environment  get-environment / get-arguments   → 空列表
//	wasi:cli/exit         exit / exit-with-code             → trap
//	wasi:cli/stdin        get-stdin                         → 空输入流
//	wasi:cli/stdout       get-stdout                        → 丢弃输出流
//	wasi:cli/stderr       get-stderr                        → 丢弃输出流
//	wasi:cli/terminal-*   get-terminal-*                    → none
//	wasi:cli/terminal-*   [resource-drop]terminal-*         → no-op
//
// 全部用 WithGoModuleFunction 直接按 core ABI 版本声明签名（不用 witgo 的
// 类型映射），因为这些函数的 ABI 形态简单且固定：
//
//	(retptr i32) -> ()          返回 list / option（间接返回）
//	() -> (i32)                 返回 own<T> 句柄
//	(i32) -> ()                 接收 result / enum 判别值
package v0_2

import (
	"context"
	"fmt"
	"io"

	manager_io "github.com/456vv/x/vweb_dynamic/internal/wazero/manager/io"
	"github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	i32 = api.ValueTypeI32
)

// writeEmptyList 在 retptr 处写入空的 list（ptr=0, len=0）。
func writeEmptyList(mod api.Module, retptr uint32) bool {
	mem := mod.Memory()
	if mem == nil {
		return false
	}
	return mem.WriteUint32Le(retptr, 0) && mem.WriteUint32Le(retptr+4, 0)
}

// writeNoneOption 在 retptr 处写入 none（tag=0，payload 全零）。
// option<resource> 的布局为 {u8 tag, 对齐后的 i32 payload}，共 8 字节。
func writeNoneOption(mod api.Module, retptr uint32) bool {
	mem := mod.Memory()
	if mem == nil {
		return false
	}
	return mem.WriteUint32Le(retptr, 0) && mem.WriteUint32Le(retptr+4, 0)
}

// ---------------------------------------------------------------------------
// wasi:cli/environment
// ---------------------------------------------------------------------------

type wasiEnvironment struct{}

func NewEnvironment() wasip2.Implementation { return &wasiEnvironment{} }

func (i *wasiEnvironment) Name() string { return "wasi:cli/environment" }
func (i *wasiEnvironment) Versions() []string {
	return []string{"0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7",
		"0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12"}
}

func (i *wasiEnvironment) Instantiate(_ context.Context, _ *wasip2.Host, builder wazero.HostModuleBuilder) error {
	// get-environment() -> list<tuple<string,string>>：返回空（不暴露宿主环境变量）
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, mod api.Module, stack []uint64) {
			if !writeEmptyList(mod, uint32(stack[0])) {
				panic("wasi:cli/environment: cannot write return area")
			}
		}), []api.ValueType{i32}, nil).
		Export("get-environment")

	// get-arguments() -> list<string>：返回空（不暴露宿主 argv）
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, mod api.Module, stack []uint64) {
			if !writeEmptyList(mod, uint32(stack[0])) {
				panic("wasi:cli/environment: cannot write return area")
			}
		}), []api.ValueType{i32}, nil).
		Export("get-arguments")

	return nil
}

// ---------------------------------------------------------------------------
// wasi:cli/exit
// ---------------------------------------------------------------------------

// ExitError 由 wasi:cli/exit 触发，宿主侧可用 errors.As 判定。
type ExitError struct {
	Code uint32
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("wasi:cli/exit: guest exited with code %d", e.Code)
}

type wasiExit struct{}

func NewExit() wasip2.Implementation { return &wasiExit{} }

func (i *wasiExit) Name() string { return "wasi:cli/exit" }
func (i *wasiExit) Versions() []string {
	return []string{"0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7",
		"0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12"}
}

func (i *wasiExit) Instantiate(_ context.Context, _ *wasip2.Host, builder wazero.HostModuleBuilder) error {
	// exit(status: result) -> ()：判别值 0 = ok，1 = err
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
			panic(&ExitError{Code: uint32(stack[0])})
		}), []api.ValueType{i32}, nil).
		Export("exit")

	// exit-with-code(code: u8) -> ()（wasip2 的扩展，TinyGo 的 libc 会导入）
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
			panic(&ExitError{Code: uint32(stack[0]) & 0xFF})
		}), []api.ValueType{i32}, nil).
		Export("exit-with-code")

	return nil
}

// ---------------------------------------------------------------------------
// wasi:cli/stdin | stdout | stderr
// ---------------------------------------------------------------------------

type wasiStdio struct {
	name   string
	handle func(*manager_io.StreamManager) uint32
}

func NewStdin(sm *manager_io.StreamManager) wasip2.Implementation {
	return &wasiStdio{name: "wasi:cli/stdin", handle: func(sm *manager_io.StreamManager) uint32 {
		// 空输入流：立即 EOF
		return sm.Add(&manager_io.Stream{Reader: emptyReader{}})
	}}
}

func NewStdout(sm *manager_io.StreamManager) wasip2.Implementation {
	return &wasiStdio{name: "wasi:cli/stdout", handle: func(sm *manager_io.StreamManager) uint32 {
		// 丢弃输出流：与 ModuleConfig.WithStdout(io.Discard) 默认一致
		return sm.Add(&manager_io.Stream{Writer: io.Discard})
	}}
}

func NewStderr(sm *manager_io.StreamManager) wasip2.Implementation {
	return &wasiStdio{name: "wasi:cli/stderr", handle: func(sm *manager_io.StreamManager) uint32 {
		return sm.Add(&manager_io.Stream{Writer: io.Discard})
	}}
}

func (i *wasiStdio) Name() string { return i.name }
func (i *wasiStdio) Versions() []string {
	return []string{"0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7",
		"0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12"}
}

func (i *wasiStdio) Instantiate(_ context.Context, h *wasip2.Host, builder wazero.HostModuleBuilder) error {
	// 该方法形如 get-stdin / get-stdout / get-stderr
	export := "get-" + i.name[len("wasi:cli/"):]
	handle := i.handle

	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
			stack[0] = uint64(handle(h.StreamManager()))
		}), nil, []api.ValueType{i32}).
		Export(export)

	return nil
}

// ---------------------------------------------------------------------------
// wasi:cli/terminal-input | terminal-output
// ---------------------------------------------------------------------------

// wasiTerminalResource 只导出 [resource-drop]：宿主从不创建这两种资源，
// 因此 drop 是 no-op（guest 手里的句柄只可能来自 get-terminal-*，而我们返回 none）。
type wasiTerminalResource struct {
	name string
}

func NewTerminalInput() wasip2.Implementation {
	return &wasiTerminalResource{name: "wasi:cli/terminal-input"}
}
func NewTerminalOutput() wasip2.Implementation {
	return &wasiTerminalResource{name: "wasi:cli/terminal-output"}
}

func (i *wasiTerminalResource) Name() string { return i.name }
func (i *wasiTerminalResource) Versions() []string {
	return []string{"0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7",
		"0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12"}
}

func (i *wasiTerminalResource) Instantiate(_ context.Context, _ *wasip2.Host, builder wazero.HostModuleBuilder) error {
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, _ []uint64) {
			// no-op
		}), []api.ValueType{i32}, nil).
		Export("[resource-drop]" + i.name[len("wasi:cli/"):])

	return nil
}

// ---------------------------------------------------------------------------
// wasi:cli/terminal-stdin | terminal-stdout | terminal-stderr
// ---------------------------------------------------------------------------

type wasiTerminalGet struct {
	name string
}

func NewTerminalStdin() wasip2.Implementation {
	return &wasiTerminalGet{name: "wasi:cli/terminal-stdin"}
}
func NewTerminalStdout() wasip2.Implementation {
	return &wasiTerminalGet{name: "wasi:cli/terminal-stdout"}
}
func NewTerminalStderr() wasip2.Implementation {
	return &wasiTerminalGet{name: "wasi:cli/terminal-stderr"}
}

func (i *wasiTerminalGet) Name() string { return i.name }
func (i *wasiTerminalGet) Versions() []string {
	return []string{"0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7",
		"0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12"}
}

func (i *wasiTerminalGet) Instantiate(_ context.Context, _ *wasip2.Host, builder wazero.HostModuleBuilder) error {
	export := "get-terminal-" + i.name[len("wasi:cli/terminal-"):]
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, mod api.Module, stack []uint64) {
			if !writeNoneOption(mod, uint32(stack[0])) {
				panic(i.name + ": cannot write return area")
			}
		}), []api.ValueType{i32}, nil).
		Export(export)

	return nil
}

// emptyReader 是立即 EOF 的输入流。
type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }
