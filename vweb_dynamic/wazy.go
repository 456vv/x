package vweb_dynamic

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/456vv/vweb/v3"
	"github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2"
	wasi_cli "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/cli"
	wasi_clocks "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/clocks"
	wasi_filesystem "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/filesystem"
	wasi_http "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/http"
	wasi_io "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/io"
	wasi_random "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/random"
	wasi_sockets "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/sockets"
	wasi_tls "github.com/456vv/x/vweb_dynamic/internal/wazy/wasip2/tls"
	witgo "github.com/456vv/x/vweb_dynamic/internal/wazy/witgo"
	"github.com/samyfodil/wazy"
	"github.com/samyfodil/wazy/api"
	"github.com/samyfodil/wazy/component"
	"github.com/samyfodil/wazy/imports/wasi_snapshot_preview1"
	"github.com/samyfodil/wazy/sys"
)

// Wazy 封装 wazy 运行时（wazero 的 API 兼容重写版），
// 支持两种 guest 形态，按二进制 magic 自动分流：
//
//	core module（\0asm 01 00 00 00）
//	  入口函数 + env.tf_* 裸导入（witgo 扁平 ABI）+ wasi:xxx@0.2.x 导入，
//	  由 internal/wazy/{witgo,wasip2} 服务（wazero.go 的移植副本）。
//
//	component（\0asm 0d 00 01 00）
//	  按 WIT 契约调用（见 wit/vweb-dynamic.wit）：每次 Execute 用
//	  component.Instantiate 新建实例，WASI 由 component.WithWASI 提供，
//	  env 桥以组件导入形式注册（component_env.go）。默认入口 "render"。
//
// 与 Wazero 的差异（只影响宿主实现，不影响 guest 侧 ABI）：
//   - 入口调用统一走 internal/wazy/witgo（由 internal/wazero/witgo 移植，逻辑一致）；
//   - env 句柄桥（tf_*）与 Wazero 共用 envbridge.go，只是适配层不同；
//   - wasip2（wasi:io/clocks/random/filesystem/sockets/tls/http @0.2.x）
//     由 internal/wazy/wasip2 提供（internal/wazero/wasip2 的移植副本）；
//   - **只有 Wazy 支持 component 形态**；Wazero 会在 Parse 阶段明确报错；
//   - wazy 没有 WithCloseOnContextDone 这个运行时选项：任何 guest 循环都可被
//     ctx 打断，且被打断后模块仍可用（不自动关闭）。需要「取消即关闭 Module」
//     的 wazero 语义时，打开 Wazy.CloseOnContextDone（见字段注释）。
//
// 注意：wazy 自带的 imports/wasip2 走的是**组件模型**（component.Instantiate），
// 与本包服务的 core WASM 导入是两套机制，因此这里不用它，而用移植的 wasip2.Host。
//
// 并发模型：
//   - 同一实例上多个 Execute / ExecuteContext 可并发（各自独立 Module 实例）。
//   - Close / Parse 与 Execute* 互斥：Execute* 持读锁贯穿整个生命周期，
//     Close/Parse 持写锁，保证不会对已关闭的 Runtime/CompiledModule 继续使用。
//   - Runtime 与 CompiledModule 本身支持并发 Instantiate。
type Wazy struct {
	mu        sync.RWMutex // 保护 runtime / cm / rootPath / pagePath / cache
	rootPath  string       // 文件目录（用于 FS 挂载与编译缓存）
	pagePath  string       // 文件路径（用于默认入口名推导）
	entryName string       // 保留字段（与原结构兼容；入口名仍由 Execute 参数与 entryname 推导）

	runtime wazy.Runtime
	cm      wazy.CompiledModule
	cache   wazy.CompilationCache // 目录缓存时持有，Close 时释放（Runtime.Close 不会关闭共享 cache）

	// envTable 是与 Runtime 同寿命的句柄表，承载 TemplateFunc 与 root 对象。
	envTable *envHandleTable

	// host 是 wasip2.Host 实例，持有 filesystem/http/tls/sockets/stream 等管理器。
	// parse 重入与 Close 时必须显式关闭，否则 *os.File / net.Conn / http.Transport
	// 空闲连接等真实资源不会被释放。
	host *wasip2.Host

	// ---- 组件（component）形态 ----
	//
	// componentBytes 非空表示本次 Parse 的是 component（magic \0asm 0d 00 01 00），
	// 此时不走 cm/envTable/host（组件的 WASI 由 component.WithWASI 提供），
	// 而是在每次 Execute 时 component.Instantiate 一个新实例。
	componentBytes []byte
	componentCache *component.CompileCache

	// ---- 组件形态的 WASI 通道（零值即默认：stdio 丢弃、env/args 空、FS 挂 rootPath）----

	// ComponentStdout / ComponentStderr 是 wasi:cli/std{out,err} 的落地 writer；
	// nil 表示 io.Discard（与 core 形态默认一致）。
	ComponentStdout io.Writer
	ComponentStderr io.Writer

	// ComponentStdin 是 wasi:cli/stdin 的输入；nil 表示立即 EOF。
	ComponentStdin io.Reader

	// ComponentEnv 是 wasi:cli/environment 的 "KEY=VALUE" 列表（nil 表示空）。
	ComponentEnv []string

	// ComponentArgs 是 wasi:cli/environment 的 argv（**不含** argv[0]）。
	ComponentArgs []string

	// ComponentFS 是 wasi:filesystem/preopens 暴露的目录；
	// nil 时若 rootPath 非空则自动把 rootPath 挂到 "/"（与 core 形态一致）。
	ComponentFS wazy.FSConfig

	// ComponentHTTP 启用 wasi:http（服务端 incoming-handler / 客户端 outgoing-handler）。
	ComponentHTTP bool

	// Interpreter 强制使用解释器引擎（默认 false：wazy 自动选择，
	// 平台支持编译器时用编译器，否则回退解释器）。仅供对比/调试使用。
	Interpreter bool

	// CloseOnContextDone 让 ctx 取消/超时时**主动关闭**当前 Module 实例，
	// 对齐 wazero 的 RuntimeConfig.WithCloseOnContextDone(true) 语义。
	//
	// 默认 false（wazy 原生语义）：ctx 被取消后，guest 在下一个循环/函数入口
	// 检查点中断；若此刻正卡在 host 函数（如 tf_call 进入一个阻塞的模板函数），
	// 要等该函数返回、控制权回到 guest 才中断，且 Module 仍可用。
	//
	// 置 true 后，取消瞬间 Module 即被关闭：阻塞的 host 函数返回后，guest
	// 调用立即以「module closed」失败，不再继续执行后续 guest 代码，
	// 资源（wasip2 manager 持有的 fd/连接）也能更早回收。
	CloseOnContextDone bool

	// ---- 沙箱护栏（0/false 表示使用运行时默认值）----

	// MemoryLimitPages 覆盖每个内存实例允许的最大页数（64KiB/页）。
	// 0 表示运行时默认（32 位内存 4GiB）。用于限制不可信 guest 的内存上限。
	MemoryLimitPages uint32

	// TableLimitElements 覆盖每个表的元素上限。0 表示运行时默认。
	TableLimitElements uint32

	// MemoryCapacityFromMax 按内存声明的 max 预分配容量（而非按需增长）。
	// 用于把「内存增长失败」提前到实例化阶段，代价是启动即占满。
	MemoryCapacityFromMax bool

	// CoreFeatures 覆盖启用的 WebAssembly 特性集；0 表示默认 api.CoreFeaturesV2。
	// wazy 额外支持 api.CoreFeaturesV3（GC / threads / 异常处理 / memory64 等），
	// 开启后即可运行用到这些提案的 guest（wazero 目前只到 V2）。
	CoreFeatures api.CoreFeatures

	// ReadOnlyCache 以只读方式打开编译缓存目录（NewCompilationCacheWithDirReadOnly）。
	// 适合只读根文件系统/容器镜像：命中缓存即用，未命中则退回内存编译。
	ReadOnlyCache bool

	// RootAsFirstArg 控制 Execute 的 in[0] 与 host.Call 的关系（默认 false）。
	//
	//	false（默认，兼容旧路径）：
	//	  - in 全部传给 host.Call（须全部可被 witgo 扁平化：标量/string/slice 等）
	//	  - 若 in[0] != nil，同时 box 为 root，供 tf_root_handle（旧 guest 不调用则无影响）
	//	  - 若 in[0] 是 struct/map/任意复杂 any，host.Call 仍会扁平化失败——与改前行为一致
	//
	//	true（模板点对象推荐）：
	//	  - in[0] 仅 box 为 root，不传给 host.Call
	//	  - in[1:] 传给 host.Call（应为可扁平类型；无额外参数时入口为 0 形参）
	//	  - guest 用 tf_root_handle() 取点对象
	RootAsFirstArg bool
}

// Parse 从 io.Reader 解析并编译 WASM。
// 若此前已解析过，会先安全关闭旧 Runtime 再编译新模块（可重入）。
func (T *Wazy) Parse(r io.Reader) (err error) {
	if r == nil {
		return errors.New("reader is nil")
	}
	contact, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return T.parse(contact)
}

// ParseFile 从文件路径解析并编译 WASM。
func (T *Wazy) ParseFile(p string) error {
	if p == "" {
		return errors.New("path is empty")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return T.parse(b)
}

// ParseText 从字符串内容解析（实现原先缺失的功能）。
func (T *Wazy) ParseText(name, content string) error {
	return T.parse([]byte(content))
}

// SetPath 设置根目录与页面路径（用于 FS 挂载与默认入口名）。
// 并发安全：可与 Execute 并发调用（读侧使用快照）。
func (T *Wazy) SetPath(root, page string) {
	T.mu.Lock()
	T.rootPath = root
	T.pagePath = page
	T.mu.Unlock()
}

// parse 核心解析与编译逻辑。
// 创建带编译缓存的 Runtime，实例化 WASI preview1，编译用户 WASM，并导出句柄式 env 模块。
// 可重入：若已有 Runtime 会先关闭再重建。
func (T *Wazy) parse(calcWasm []byte) error {
	if len(calcWasm) == 0 {
		return errors.New("wasm binary is empty")
	}
	// 护栏：WithMemoryCapacityFromMax 在没有内存页上限时会把「未声明 max」
	// 按 4GiB 预分配，实测直接 OOM。
	if T.MemoryCapacityFromMax && T.MemoryLimitPages == 0 {
		return errors.New("Wazy.MemoryCapacityFromMax requires MemoryLimitPages (otherwise 4GiB is reserved eagerly)")
	}

	T.mu.Lock()
	defer T.mu.Unlock()

	// 先关闭旧资源，避免泄漏
	_ = T.closeLocked()

	ctx := context.Background()

	// 编译缓存：优先使用 rootPath 磁盘缓存，失败则降级为纯内存缓存
	var cache wazy.CompilationCache
	if T.rootPath != "" {
		root := filepath.Clean(T.rootPath)
		dir := filepath.Join(root, ".cache")
		var c wazy.CompilationCache
		var err error
		if T.ReadOnlyCache {
			c, err = wazy.NewCompilationCacheWithDirReadOnly(dir)
		} else {
			c, err = wazy.NewCompilationCacheWithDir(dir)
		}
		if err == nil {
			cache = c
		}
	}

	// 引擎选择：默认交给 wazy 自动决定（平台支持编译器就用编译器，否则解释器）。
	var config wazy.RuntimeConfig
	if T.Interpreter {
		config = wazy.NewRuntimeConfigInterpreter()
	} else {
		config = wazy.NewRuntimeConfig()
	}
	// 注意：wazy 没有 WithCloseOnContextDone，guest 循环始终可被 ctx 打断；
	// 「取消即关闭 Module」由 Wazy.CloseOnContextDone 在 ExecuteContext 里实现。
	features := T.CoreFeatures
	if features == 0 {
		features = api.CoreFeaturesV2
	}
	config = config.
		WithDebugInfoEnabled(true).
		WithCoreFeatures(features)
	if T.MemoryLimitPages > 0 {
		config = config.WithMemoryLimitPages(T.MemoryLimitPages)
	}
	if T.TableLimitElements > 0 {
		config = config.WithTableLimitElements(T.TableLimitElements)
	}
	if T.MemoryCapacityFromMax {
		config = config.WithMemoryCapacityFromMax(true)
	}
	if cache != nil {
		config = config.WithCompilationCache(cache)
	}

	runtime := wazy.NewRuntimeWithConfig(ctx, config)

	// 兼容旧 WASI preview1（组件内部的 core module 也可能用到它）
	wasi_snapshot_preview1.MustInstantiate(ctx, runtime)

	// 组件形态：组件自带 WASI（component.WithWASI），不需要 env host module 与
	// wasip2.Host；这里只保留 Runtime 与组件编译缓存，Execute 时再实例化。
	if isComponentBin(calcWasm) {
		T.runtime = runtime
		T.cache = cache
		T.componentBytes = append([]byte(nil), calcWasm...)
		T.componentCache = component.NewCompileCache()
		return nil
	}

	// host 在失败路径上也要关闭（manager 持有真实 fd / net.Conn / 空闲连接）。
	var h *wasip2.Host

	// 失败清理：Runtime 会关闭它创建的所有模块；cache 是共享的，需单独关闭。
	fail := func(err error) error {
		_ = runtime.Close(ctx)
		if h != nil {
			h.Close()
		}
		if cache != nil {
			_ = cache.Close(ctx)
		}
		return err
	}

	// WASI preview2：与 internal/wazero/wasip2 同构，服务 core WASM 的
	// wasi:io / clocks / random / filesystem / sockets / tls / http @0.2.0 导入。
	h = wasip2.NewHost(
		wasi_io.Module("0.2.0"),
		wasi_random.Module("0.2.0"),
		wasi_clocks.Module("0.2.0"),
		wasi_filesystem.Module("0.2.0"),
		wasi_sockets.Module("0.2.0"),
		// tls 的版本键是 "0.2.0-draft"（见 wasip2/tls/api.go 的 switch），
		// 传 "0.2.0" 会静默跳过，导致 wasi:tls/types 未注册。
		wasi_tls.Module("0.2.0-draft"),
		wasi_http.Module("0.2.0"),
		// wasi:cli 是最小子集（空环境/参数、exit→trap、stdio→discard、
		// terminal→none），只为让真实 wasip2 guest 能实例化运行。
		wasi_cli.Module("0.2.0"),
	)
	if err := h.Instantiate(ctx, runtime); err != nil {
		return fail(fmt.Errorf("instantiate wasip2.Host: %w", err))
	}

	// 预打开目录：wasi:filesystem/preopens.get-directories 返回 rootPath
	if T.rootPath != "" {
		if err := registerWazyPreopens(h, map[string]string{"/": filepath.Clean(T.rootPath)}); err != nil {
			return fail(err)
		}
	}

	cm, err := runtime.CompileModule(ctx, calcWasm)
	if err != nil {
		return fail(fmt.Errorf("compile wasm module: %w", err))
	}

	// 导出 env：句柄式 TemplateFunc 桥（与 Wazero 共用 envbridge.go）
	builder := runtime.NewHostModuleBuilder("env")
	table := newEnvHandleTable()
	registerWazyEnvTemplateAPI(builder, table)
	if _, err := builder.Instantiate(ctx); err != nil {
		return fail(fmt.Errorf("instantiate env host module: %w", err))
	}

	T.runtime = runtime
	T.cm = cm
	T.cache = cache
	T.envTable = table
	T.host = h
	return nil
}

// registerWazyPreopens 把宿主目录登记为 guest 的预打开目录。
// 与 wazero.go 的 registerPreopens 同构；AddPreopen 返回 0 表示登记失败，
// 此时 f 未被 host 接管，必须关闭，否则 fd 泄漏。
func registerWazyPreopens(h *wasip2.Host, dirs map[string]string) error {
	for guestPath, hostPath := range dirs {
		f, err := os.Open(hostPath)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		if !st.IsDir() {
			f.Close()
			return fmt.Errorf("preopen %q is not a directory", hostPath)
		}
		if handle := h.AddPreopen(f, guestPath); handle == 0 {
			f.Close()
			return fmt.Errorf("add preopen %q failed", guestPath)
		}
	}
	return nil
}

// Execute 是 ExecuteContext 的便捷包装，使用 context.Background()，
// 无法从外部取消；执行期间不会被请求级超时或取消中断。
func (T *Wazy) Execute(name string, out io.Writer, in ...any) error {
	var ctx context.Context
	if len(in) > 0 {
		if dot, ok := in[0].(vweb.DotContexter); ok {
			ctx = dot.Context()
		}
	}
	return T.ExecuteContext(ctx, name, out, in...)
}

// ExecuteContext 同 Execute，但支持请求级 ctx 取消与超时。
//
// wazy 的 guest 代码始终可被 ctx 打断（无需像 wazero 那样配置
// WithCloseOnContextDone）：被取消/超时时，挂起的 Guest 调用会返回
// 包装了 context.Canceled / context.DeadlineExceeded 的错误，
// 并且模块仍然可用（等同于一次 trap），本函数在返回前统一关闭模块。
//
// in[0] 的语义由 T.RootAsFirstArg 控制（见 Wazy 结构体注释）。
func (T *Wazy) ExecuteContext(ctx context.Context, name string, out io.Writer, in ...any) (err error) {
	if out == nil {
		return errors.New("out writer is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	T.mu.RLock()
	defer T.mu.RUnlock()

	if T.runtime == nil {
		return errTemplateNotParse
	}
	// 组件形态：交给 wazy_component.go
	if len(T.componentBytes) > 0 {
		return T.executeComponent(ctx, name, out, in...)
	}
	if T.cm == nil {
		return errTemplateNotParse
	}

	fsConfig := wazy.NewFSConfig()
	if T.rootPath != "" {
		fsConfig = fsConfig.WithDirMount(filepath.Clean(T.rootPath), "/")
	}

	config := wazy.NewModuleConfig().
		WithFSConfig(fsConfig).
		WithName("").
		// 关闭「实例化时自动调用 _start」，改由下面按 _initialize / _start 显式调用，
		// 避免 command 模块的 _start 被实例化逻辑与入口调用各执行一次。
		WithStartFunctions().
		WithWalltime(func() (sec int64, nsec int32) {
			t := time.Now()
			return t.Unix(), int32(t.Nanosecond())
		}, sys.ClockResolution(time.Microsecond.Nanoseconds())).
		WithStdout(io.Discard).
		WithStderr(io.Discard).
		WithRandSource(rand.Reader).
		WithArgs("vweb_dynamic")

	mod, err := T.runtime.InstantiateModule(ctx, T.cm, config)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("instantiate module cancelled: %w", ctxErr)
		}
		return fmt.Errorf("instantiate module: %w", err)
	}
	// 用独立 ctx 关闭模块：请求 ctx 已取消时 mod.Close(ctx) 会立刻返回而不做清理。
	defer mod.Close(context.Background())
	// 清 witgo hostCache：mod 关闭后不删除会随 module 数量线性泄漏。
	defer witgo.ReleaseHost(mod)

	// CloseOnContextDone：ctx 取消/超时即关闭本 Module（对齐 wazero 的
	// WithCloseOnContextDone）。关闭后仍在跑的 guest 调用会立即失败，
	// 卡在 host 函数里的调用则在 host 函数返回后立刻结束，不再继续执行 guest 代码。
	if T.CloseOnContextDone {
		stop := context.AfterFunc(ctx, func() {
			_ = mod.Close(context.Background())
		})
		defer stop()
	}

	if T.envTable != nil {
		defer T.envTable.setErr(mod, nil)
		defer T.envTable.releaseModule(mod)
	}

	// root 对象：仅在有 in[0] 时 box/清理
	if T.envTable != nil && len(in) > 0 && in[0] != nil {
		if rootHandle := T.envTable.put(in[0]); rootHandle != 0 {
			T.envTable.setRoot(mod, rootHandle)
			defer func() {
				T.envTable.clearRoot(mod)
				T.envTable.drop(rootHandle)
			}()
		}
	}

	// 优先调用 Component 风格的 _initialize；兼容旧 command 模块的 _start。
	if initFn := mod.ExportedFunction("_initialize"); initFn != nil {
		if _, cerr := initFn.Call(ctx); cerr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return fmt.Errorf("call _initialize cancelled: %w", ctxErr)
			}
			return fmt.Errorf("failed to call _initialize: %w", cerr)
		}
	} else if startFn := mod.ExportedFunction("_start"); startFn != nil {
		if _, cerr := startFn.Call(ctx); cerr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return fmt.Errorf("call _start cancelled: %w", ctxErr)
			}
			if exitErr, ok := cerr.(*sys.ExitError); ok {
				if exitErr.ExitCode() != 0 {
					return fmt.Errorf("module _start exited with code %d: %w", exitErr.ExitCode(), cerr)
				}
				// code == 0：正常退出，继续执行入口函数
			} else {
				return fmt.Errorf("failed to call _start: %w", cerr)
			}
		}
	}

	// _start 里调用 proc_exit(0) 会关闭模块：此时再建 host / 调入口只会得到
	// "模块未导出任何可识别的内存管理函数" 这种难懂的报错，这里提前给出明确原因。
	// （command 风格 guest 的 main 已经跑完，无法再导出模板入口。）
	if mod.IsClosed() {
		return fmt.Errorf("module closed by proc_exit during _initialize/_start; "+
			"command-style guest cannot export entry %q (build a wasip2 component/`_initialize` guest instead)",
			entryname(name, T.pagePath))
	}

	host, err := witgo.NewHost(mod)
	if err != nil {
		return fmt.Errorf("new witgo host: %w", err)
	}

	// flatIn 决定哪些参数传给入口函数。
	// RootAsFirstArg=false（默认）：全部传；in[0] 同时作为 root。
	// RootAsFirstArg=true：in[0] 只作 root，in[1:] 传给入口。
	var flatIn []any
	if T.RootAsFirstArg && len(in) > 0 {
		flatIn = in[1:]
	} else {
		flatIn = in
	}

	// 默认模式下对 flatIn 全体做保守预检：复杂对象（struct/array/map）提前返回明确错误，
	// 让用户改用 RootAsFirstArg=true + tf_root_handle，而不是在 witgo 内部看到难读报错。
	// 注意：isLikelyFlatABIValue 是“保守判定”，不是 witgo.flattenParam 的等价物。
	if !T.RootAsFirstArg {
		for i, v := range flatIn {
			if v == nil {
				continue
			}
			if !isLikelyFlatABIValue(v) {
				return fmt.Errorf("vweb_dynamic: flatIn[%d] type %T is not Wasm-flat-friendly; "+
					"set Wazy.RootAsFirstArg=true and use tf_root_handle in guest, "+
					"or pass only scalar/string/scalar-slice args", i, v)
			}
		}
	}

	name = entryname(name, T.pagePath)
	var body []byte
	if cerr := host.Call(ctx, name, &body, flatIn...); cerr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("call entry %q cancelled: %w", name, ctxErr)
		}
		return fmt.Errorf("call entry %q: %w", name, cerr)
	}

	if len(body) > 0 {
		if _, werr := out.Write(body); werr != nil {
			return fmt.Errorf("write body: %w", werr)
		}
	}
	return nil
}

// Close 关闭底层 Runtime 与编译缓存（幂等）。关闭后不应再调用 Execute。
// 会等待当前正在进行的 Execute 结束后再关闭，保证并发安全。
func (T *Wazy) Close() error {
	T.mu.Lock()
	defer T.mu.Unlock()
	return T.closeLocked()
}

// closeLocked 在已持有写锁的前提下关闭资源。
// 顺序：先关 Runtime（停止所有 guest 调用），再清句柄表，最后关 CompilationCache。
// 先关 Runtime 是关键：否则 clear() 之后仍可能有 in-flight guest 访问失效句柄。
func (T *Wazy) closeLocked() error {
	var firstErr error
	if T.runtime != nil {
		if err := T.runtime.Close(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
		T.runtime = nil
		T.cm = nil
	}
	// Runtime 关闭后 Guest 已停止；再关闭 host 释放 manager 资源
	// （filesystem 描述符、socket、http 空闲连接、tls.Conn、stream 后台 goroutine 等）。
	if T.host != nil {
		T.host.Close()
		T.host = nil
	}
	if T.envTable != nil {
		T.envTable.clear()
		T.envTable = nil
	}
	// 组件形态的编译缓存与字节
	if T.componentCache != nil {
		_ = T.componentCache.Close(context.Background())
		T.componentCache = nil
	}
	T.componentBytes = nil
	if T.cache != nil {
		if err := T.cache.Close(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
		T.cache = nil
	}
	return firstErr
}
