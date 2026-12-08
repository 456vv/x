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
	"github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2"
	wasi_cli "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/cli"
	wasi_clocks "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/clocks"
	wasi_filesystem "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/filesystem"
	wasi_http "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/http"
	wasi_io "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/io"
	wasi_random "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/random"
	wasi_sockets "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/sockets"
	wasi_tls "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/tls"
	witgo "github.com/456vv/x/vweb_dynamic/internal/wazero/witgo"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// Wazero 封装 wazero 运行时，用于执行 WASI 风格的 **core module** WASM 模板模块。
//
// 注意：wazero 没有 WebAssembly 组件模型（component），因此 Parse 遇到
// component（magic \0asm 0d 00 01 00）会直接返回明确错误；
// 需要跑组件请用 Wazy（它按 magic 自动分流，见 wazy_component.go）。
//
// 并发模型：
//   - 同一实例上多个 Execute / ExecuteContext 可并发（各自独立 Module 实例）。
//   - Close / Parse 与 Execute* 互斥：Execute* 持读锁贯穿整个生命周期，
//     Close/Parse 持写锁，保证不会对已关闭的 Runtime/CompiledModule 继续使用。
//   - Runtime 与 CompiledModule 本身支持并发 Instantiate。
type Wazero struct {
	mu        sync.RWMutex // 保护 runtime / cm / rootPath / pagePath / cache
	rootPath  string       // 文件目录（用于 FS 挂载与编译缓存）
	pagePath  string       // 文件路径（用于默认入口名推导）
	entryName string       // 保留字段（与原结构兼容；入口名仍由 Execute 参数与 entryname 推导）
	runtime   wazero.Runtime
	cm        wazero.CompiledModule
	cache     wazero.CompilationCache // 目录缓存时持有，Close 时释放（Runtime.Close 不会关闭共享 cache）

	// host 是 wasip2.Host 实例，持有 filesystem/http/tls/sockets/stream 等管理器。
	// parse 重入与 Close 时必须显式关闭，否则 *os.File / net.Conn / http.Transport
	// 空闲连接等真实资源不会被释放。
	host *wasip2.Host

	// envTable 是与 Runtime 同寿命的句柄表，承载 TemplateFunc 与 root 对象。
	envTable *envHandleTable

	// Interpreter 强制使用解释器引擎（默认 false：wazero 自动选择，
	// 平台支持编译器时用编译器，否则回退解释器）。仅供对比/调试使用，
	// 与 Wazy.Interpreter 同义，便于两个后端做 A/B。
	Interpreter bool

	// CloseOnContextDone 交回 wazero 的原生「ctx 结束即中断 guest」
	// （RuntimeConfig.WithCloseOnContextDone(true)）。
	//
	// 默认 false（快）：wazero 打开这个选项后，**每次 guest 调用**都要额外起一个
	// goroutine 监听 ctx——实测（i7-4700MQ / Windows）一次空入口调用从 97 µs
	// 涨到 1046 µs，占小页面请求时间的三分之二。
	//
	// 关闭时的取消语义：ctx 只在**进入** ExecuteContext 时检查一次；
	// 渲染中途取消不会打断正在跑的 guest（一次页面渲染通常只有几毫秒，
	// 代价是这一次白做）。原因是 wazero 的 mod.Close 会等 guest 返回，
	// 无法打断死循环——唯一能硬中断的开关就是这个选项。
	//
	// 页面来自不可信来源、必须能掐死死循环时：打开它（接受 1ms/次），
	// 或改用 Wazy（它的引擎本身可中断，每次调用只要 ~60 µs）。
	CloseOnContextDone bool

	// ReuseInstances 复用 WASM 模块实例（默认 false）。
	//
	// 打开后每次 Execute 不再新建模块，而是从池里取一个「已经跑过
	// _initialize、带 witgo host」的实例：固定开销实测从 ~500 µs 降到 ~100 µs
	// （docs/wasm-performance.md）。池里的实例数由 MaxIdleInstances 限制。
	//
	// 隔离边界：
	//   - 宿主侧每个请求结束后都会清干净（tf_* 句柄、root 对象、错误槽），
	//     所以点对象/模板函数不会串味；
	//   - **guest 自己的状态会跨请求保留**：package 级变量、TinyGo 堆与 GC 水位。
	//     页面必须是「点对象的纯函数」（渲染不依赖、也不累积跨请求状态），
	//     否则会看到上一个请求的残留。模板块、累加计数、全局 map 都属于雷区。
	//
	// 触发下面任一情况时，该实例会被销毁而不是放回池里：
	// guest 调用了 proc_exit、ctx 取消（CloseOnContextDone）关闭了模块、
	// 本次调用返回错误。
	ReuseInstances bool

	// MaxIdleInstances 池里最多保留多少个空闲实例（0 表示默认 8）。
	// 只在 ReuseInstances 打开时生效；每个实例自带一块线性内存（本仓库的
	// 示例 guest 是 512 KiB），所以别设太大。
	MaxIdleInstances int

	// pool 是当前这一代 runtime/compiled module 的实例池；nil 表示不复用。
	// 受 mu 保护：Parse/Close 持写锁重建，Execute* 持读锁使用。
	pool *instancePool

	// ---- 沙箱护栏（0/false 表示使用运行时默认值）----

	// MemoryLimitPages 覆盖每个内存实例允许的最大页数（64KiB/页）。
	// 0 表示运行时默认（4GiB）。用于限制不可信 guest 的内存上限。
	MemoryLimitPages uint32

	// MemoryCapacityFromMax 按内存声明的 max 预分配容量（而非按需增长）。
	// 用于把「内存增长失败」提前到实例化阶段，代价是启动即占满。
	//
	// 注意：wazero 没有 WithTableLimitElements，表元素上限只能通过
	// Wazy.TableLimitElements 设置（wazy 才有该 API）。
	MemoryCapacityFromMax bool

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
func (T *Wazero) Parse(r io.Reader) (err error) {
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
func (T *Wazero) ParseFile(p string) error {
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
func (T *Wazero) ParseText(name, content string) error {
	return T.parse([]byte(content))
}

// SetPath 设置根目录与页面路径（用于 FS 挂载与默认入口名）。
// 并发安全：可与 Execute 并发调用（读侧使用快照）。
func (T *Wazero) SetPath(root, page string) {
	T.mu.Lock()
	T.rootPath = root
	T.pagePath = page
	T.mu.Unlock()
}

// parse 核心解析与编译逻辑。
// 创建带编译缓存的 Runtime，实例化 WASIp2 Host，编译用户 WASM，并导出句柄式 env 模块。
// 可重入：若已有 Runtime 会先关闭再重建。
func (T *Wazero) parse(calcWasm []byte) error {
	if len(calcWasm) == 0 {
		return errors.New("wasm binary is empty")
	}
	// 护栏：WithMemoryCapacityFromMax 在没有内存页上限时会把「未声明 max」
	// 按 4GiB 预分配（可参考 wazero 官方文档），极易 OOM。
	if T.MemoryCapacityFromMax && T.MemoryLimitPages == 0 {
		return errors.New("Wazero.MemoryCapacityFromMax requires MemoryLimitPages (otherwise 4GiB is reserved eagerly)")
	}
	// wazero 没有 WebAssembly 组件模型：遇到 component 明确报错，
	// 而不是让 CompileModule 抛出难以理解的 decode 错误。
	if isComponentBin(calcWasm) {
		return errComponentUnsupported
	}

	T.mu.Lock()
	defer T.mu.Unlock()

	// 先关闭旧资源，避免泄漏
	_ = T.closeLocked()

	ctx := context.Background()

	// 编译缓存：优先使用 rootPath 磁盘缓存，失败则降级为纯内存缓存
	var cache wazero.CompilationCache
	if T.rootPath != "" {
		root := filepath.Clean(T.rootPath)
		if c, err := wazero.NewCompilationCacheWithDir(filepath.Join(root, ".cache")); err == nil {
			cache = c
		}
	}

	// 引擎选择：默认交给 wazero 自动决定；Interpreter 与 Wazy.Interpreter 同义，
	// 便于两个后端做 A/B 对比。
	var config wazero.RuntimeConfig
	if T.Interpreter {
		config = wazero.NewRuntimeConfigInterpreter()
	} else {
		config = wazero.NewRuntimeConfig()
	}
	config = config.
		WithDebugInfoEnabled(true).
		WithCoreFeatures(api.CoreFeaturesV2)
	// 默认不开 WithCloseOnContextDone：它让每次 guest 调用多起一个监听 goroutine
	// （实测空入口 97µs → 1046µs），取消改由 ExecuteContext 的
	// context.AfterFunc + mod.Close 完成，见 Wazero.CloseOnContextDone。
	if T.CloseOnContextDone {
		config = config.WithCloseOnContextDone(true)
	}
	if T.MemoryLimitPages > 0 {
		config = config.WithMemoryLimitPages(T.MemoryLimitPages)
	}
	if T.MemoryCapacityFromMax {
		config = config.WithMemoryCapacityFromMax(true)
	}
	if cache != nil {
		config = config.WithCompilationCache(cache)
	}

	runtime := wazero.NewRuntimeWithConfig(ctx, config)

	// 兼容旧 WASI preview1
	wasi_snapshot_preview1.MustInstantiate(ctx, runtime)

	// 创建 wasip2.Host，并启用所需模块
	h := wasip2.NewHost(
		wasi_io.Module("0.2.0"),
		wasi_random.Module("0.2.0"),
		wasi_clocks.Module("0.2.0"),
		wasi_filesystem.Module("0.2.0"),
		wasi_sockets.Module("0.2.0"),
		wasi_tls.Module("0.2.0-draft"),
		wasi_http.Module("0.2.0"),
		// wasi:cli 是最小子集（空环境/参数、exit→trap、stdio→discard、
		// terminal→none），只为让真实 wasip2 guest 能实例化运行。
		wasi_cli.Module("0.2.0"),
	)
	if err := h.Instantiate(ctx, runtime); err != nil {
		_ = runtime.Close(ctx)
		h.Close()
		if cache != nil {
			_ = cache.Close(ctx)
		}
		return fmt.Errorf("instantiate wasip2.Host: %w", err)
	}

	if T.rootPath != "" {
		err := registerPreopens(h, map[string]string{"/": filepath.Clean(T.rootPath)})
		if err != nil {
			_ = runtime.Close(ctx)
			h.Close()
			if cache != nil {
				_ = cache.Close(ctx)
			}
			return err
		}
	}
	cm, err := runtime.CompileModule(ctx, calcWasm)
	if err != nil {
		_ = runtime.Close(ctx)
		h.Close()
		if cache != nil {
			_ = cache.Close(ctx)
		}
		return fmt.Errorf("compile wasm module: %w", err)
	}

	// 导出 env：句柄式 TemplateFunc 桥
	builder := runtime.NewHostModuleBuilder("env")
	table := newEnvHandleTable()
	registerEnvTemplateAPI(builder, table)
	if _, err := builder.Instantiate(ctx); err != nil {
		_ = runtime.Close(ctx)
		h.Close()
		if cache != nil {
			_ = cache.Close(ctx)
		}
		return fmt.Errorf("instantiate env host module: %w", err)
	}

	T.runtime = runtime
	T.cm = cm
	T.cache = cache
	T.host = h
	T.envTable = table

	// 实例池属于这一代 runtime/compiled module：换代时必须重建，
	// 旧池里的实例绑定的是旧 runtime，不能跨代复用。
	if T.ReuseInstances {
		T.pool = newInstancePool(T.MaxIdleInstances, T.makeInstance, T.dropInstance)
	} else {
		T.pool = nil
	}
	return nil
}

// Execute 是 ExecuteContext 的便捷包装，使用 context.Background()，
// 无法从外部取消；执行期间不会被请求级超时或取消中断。
func (T *Wazero) Execute(entryName string, out io.Writer, in ...any) error {
	var ctx context.Context
	if len(in) > 0 {
		if dot, ok := in[0].(vweb.DotContexter); ok {
			ctx = dot.Context()
		}
	}
	return T.ExecuteContext(ctx, entryName, out, in...)
}

// ExecuteContext 同 Execute，但支持请求级 ctx 取消与超时。
//
// 取消语义取决于 Wazero.CloseOnContextDone：
//   - false（默认，快）：进入时检查一次 ctx；渲染中途取消不会打断 guest。
//   - true：wazero 在每次调用上监听 ctx，取消即中断 guest（含死循环），
//     代价是每次调用多约 1ms。
//
// in[0] 的语义由 T.RootAsFirstArg 控制（见 Wazero 结构体注释）。
func (T *Wazero) ExecuteContext(ctx context.Context, entryName string, out io.Writer, in ...any) (err error) {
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

	if T.runtime == nil || T.cm == nil {
		return errTemplateNotParse
	}

	// 取实例：开了 ReuseInstances 就从池里复用，否则每次新建（旧行为）。
	inst, err := T.acquireInstance(ctx)
	if err != nil {
		return err
	}
	// ok 只有整条链路走通才置 true：出错/被取消的实例不进池。
	ok := false
	defer func() { T.releaseInstance(inst, ok) }()
	mod, host := inst.mod, inst.host

	// 每请求状态清理。注意 defer 顺序：这些比 releaseInstance 后注册、
	// 先执行，所以实例回到池里时宿主侧状态已经是干净的。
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
					"set Wazero.RootAsFirstArg=true and use tf_root_handle in guest, "+
					"or pass only scalar/string/scalar-slice args", i, v)
			}
		}
	}

	entryName = entryname(entryName, T.pagePath)
	var body []byte
	if cerr := host.Call(ctx, entryName, &body, flatIn...); cerr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("call entry %q cancelled: %w", entryName, ctxErr)
		}
		return fmt.Errorf("call entry %q: %w", entryName, cerr)
	}

	if len(body) > 0 {
		if _, werr := out.Write(body); werr != nil {
			return fmt.Errorf("write body: %w", werr)
		}
	}
	ok = true
	return nil
}

// acquireInstance 取一个可用实例：池里有就复用，否则新建。
// 调用方必须持 T.mu 的读锁。
func (T *Wazero) acquireInstance(ctx context.Context) (*wasmInstance, error) {
	if T.pool != nil {
		return T.pool.acquire(ctx)
	}
	return T.makeInstance(ctx)
}

// releaseInstance 归还/销毁实例：不复用时直接销毁。
func (T *Wazero) releaseInstance(inst *wasmInstance, ok bool) {
	if T.pool != nil {
		T.pool.release(inst, ok)
		return
	}
	T.dropInstance(inst)
}

// makeInstance 实例化一个模块：InstantiateModule → _initialize/_start → witgo host。
// 池化路径下这一步每个实例只走一次，之后只复用 host.Call。
func (T *Wazero) makeInstance(ctx context.Context) (*wasmInstance, error) {
	fsConfig := wazero.NewFSConfig()
	if T.rootPath != "" {
		root := filepath.Clean(T.rootPath)
		fsConfig = fsConfig.WithDirMount(root, "/")
	}

	config := wazero.NewModuleConfig().
		WithFSConfig(fsConfig).
		WithName("").
		// 关闭「实例化时自动调用 _start」：wazero 的默认 startFunctions 是 [_start]，
		// 若保留，下面的 _initialize/_start 显式调用会让 command 模块的 _start 跑两遍
		// （main 被执行两次，且 proc_exit(0) 后模块已关闭，再调用必然失败）。
		// 与 Wazy 的实现保持一致：只显式调用一次。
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
			return nil, fmt.Errorf("instantiate module cancelled: %w", ctxErr)
		}
		return nil, fmt.Errorf("instantiate module: %w", err)
	}

	// 优先调用 Component 风格的 _initialize；兼容旧 command 模块的 _start。
	if initFn := mod.ExportedFunction("_initialize"); initFn != nil {
		if _, cerr := initFn.Call(ctx); cerr != nil {
			_ = mod.Close(context.Background())
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("call _initialize cancelled: %w", ctxErr)
			}
			return nil, fmt.Errorf("failed to call _initialize: %w", cerr)
		}
	} else if startFn := mod.ExportedFunction("_start"); startFn != nil {
		if _, cerr := startFn.Call(ctx); cerr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				_ = mod.Close(context.Background())
				return nil, fmt.Errorf("call _start cancelled: %w", ctxErr)
			}
			if exitErr, ok := cerr.(*sys.ExitError); ok && exitErr.ExitCode() == 0 {
				// code == 0：正常退出，继续执行入口函数
			} else if exitErr, ok := cerr.(*sys.ExitError); ok {
				_ = mod.Close(context.Background())
				return nil, fmt.Errorf("module _start exited with code %d: %w", exitErr.ExitCode(), cerr)
			} else {
				_ = mod.Close(context.Background())
				return nil, fmt.Errorf("failed to call _start: %w", cerr)
			}
		}
	}

	// _start 里调用 proc_exit(0) 会关闭模块：此时再建 host / 调入口只会得到
	// "模块未导出任何可识别的内存管理函数" 这种难懂的报错，这里提前给出明确原因。
	// （command 风格 guest 的 main 已经跑完，无法再导出模板入口。）
	if mod.IsClosed() {
		_ = mod.Close(context.Background())
		return nil, fmt.Errorf("module closed by proc_exit during _initialize/_start; "+
			"command-style guest cannot export entry %q (build a wasip2 component/`_initialize` guest instead)",
			entryname("", T.pagePath))
	}

	host, err := witgo.NewHost(mod)
	if err != nil {
		_ = mod.Close(context.Background())
		return nil, fmt.Errorf("new witgo host: %w", err)
	}
	return &wasmInstance{mod: mod, host: host}, nil
}

// dropInstance 销毁一个实例：关闭模块并清 witgo host 缓存（否则随实例数线性泄漏）。
func (T *Wazero) dropInstance(inst *wasmInstance) {
	if inst == nil {
		return
	}
	if mod, ok := inst.mod.(api.Module); ok {
		witgo.ReleaseHost(mod)
	}
	_ = inst.mod.Close(context.Background())
}

// Close 关闭底层 Runtime 与编译缓存（幂等）。关闭后不应再调用 Execute。
// 会等待当前正在进行的 Execute 结束后再关闭，保证并发安全。
func (T *Wazero) Close() error {
	T.mu.Lock()
	defer T.mu.Unlock()
	return T.closeLocked()
}

// closeLocked 在已持有写锁的前提下关闭资源。
// 顺序：先关实例池（销毁空闲实例），再关 Runtime（停止所有 guest 调用），
// 然后清句柄表，最后关 CompilationCache。
// 先关池是关键：池里的实例还在 runtime 里，先关 runtime 会让它们变成孤儿。
func (T *Wazero) closeLocked() error {
	var firstErr error
	if T.pool != nil {
		T.pool.closeAll()
		T.pool = nil
	}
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
	if T.cache != nil {
		if err := T.cache.Close(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
		T.cache = nil
	}
	return firstErr
}

func registerPreopens(h *wasip2.Host, dirs map[string]string) error {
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
		// AddPreopen 返回 0 表示登记失败（host 或 filesystemManager 为 nil）。
		// 此时 f 未被 host 接管，必须关闭，否则 fd 泄漏。
		if handle := h.AddPreopen(f, guestPath); handle == 0 {
			f.Close()
			return fmt.Errorf("add preopen %q failed", guestPath)
		}
	}
	return nil
}
