package vweb_dynamic

/*
Yaegi v2 版动态页面执行引擎（与 v1 的 yaegi.go 并存）。

v2 没有 interp.Eval：代码必须先是一个磁盘上的 Go 包，再由 vm.Load 载入。
所以 Parse 把页面源码（以及标头 file= 引用的文件）写到
<GoPath>/src/vweb_dynamic/pages/<页面名>/，然后按 GOPATH 模式载入该包；页面里的
第三方 import 同样从 <GoPath>/src 解析（与 v1 的 GoPath 一致）。

解析是一条流水线，任何一步失败都不动旧快照：

	标头 → 页面包源码 → this 包 + 原生符号表 → 写盘 → vm.Load → 发布快照
	(yaegi2.go)  (yaegi2_pkg.go)      (yaegi2_native.go)  (yaegi2_pkg.go)  (yaegi2.go)

与 v1 的差异（v2 的限制）：

  - 入口只能是页面包的包级函数（v1 的 Eval 还能求值任意表达式）；
    入口函数不能是可变参数（vm.Plugin.Call 不支持）也不能是泛型函数；
    实参按参数类型严格转换（v1 用 vweb.ExecCall 更宽松）。
  - vm.Plugin.Call 只允许调用导出函数，所以 Parse 为每个非导出入口生成一个
    导出包装 VwebDynamicEntryXxx；页面包名统一改写为 page（main 不能被 import），
    因此页面里不要依赖 package main 的特殊规则。
  - 模板函数包用 vm.RegisterNativePackage + ModeNative 注入（v1 是 i.Use）。
    类型检查器需要真实声明，所以生成只有声明、没有函数体的
    <GoPath>/src/vweb_dynamic/this/this.go，页面里的 import "this" 改写为
    import "vweb_dynamic/this"。页面不能 import 自己的 "this" 包。
  - 载入时就执行包的 init 与包级变量初始化（v1 的 Eval 也是）。

导入（标准库 / 第三方库 / 原生符号表）：

  - 标准库由 Yaegi v2 内建（stdtypes + stdsyms），不需要 v1 的
    stdlib/syscall/unsafe 符号表。默认（Unrestricted + RealProcess）就是真实的
    标准库。例外：expvar、net/http/pprof、testing/quick 需要宿主
    import .../v2/stdsyms/sideeffect，否则载入期报错。
  - 第三方库默认按源码解释，从 <GoPath>/src/<import path>（或 src/vendor）
    解析，依赖闭包要齐全；不读 go.mod、不下载模块。cgo 包（CgoEnabled=false）
    与只有汇编实现的函数不能跑。
  - 原生符号表（宿主编译进来的包，相当于 v1 的 yaegi_lib）：用 Yaegi2.Native
    声明，Parse 时自动 vm.RegisterNativePackage + 生成内存声明桩 + 设
    ModeNative。符号表不带类型信息，声明桩必须与原生类型逐字段对齐（VM 按字段
    下标取值，顺序错了会静默读到别的字段）。安全模式在 AOT 打开时不允许对
    "有 AOT 副本的包"用 ModeNative（Yaegi2CheckOptions）。
  - AOT 副本：编译进宿主的副本包（cmd/aotgen 生成，init 里 vm.RegisterAOT）。
    本包不 import 任何副本（因此不带 aot/all 的 14MB 标准库副本），要哪些就在
    宿主里 import 哪些：

        import _ "your/module/aot/github.com/foo/bar"

    注册了副本时 AOT 就用它们，没注册的包照旧 native / interpreted；一个副本
    都没有时 AOT 自动关闭，标准库用真实实现。只生成需要的几个包也完全可以：

        bin/aotgen -o your/module/aot fmt errors encoding/json

    GOPATH 里找到的第三方包没有模块版本，过不了 vm 的副本版本检查
    （module + 版本 + 源码哈希都要与页面那边的源码一致），所以能用的 AOT
    只有标准库副本。

两种载入模式（Yaegi2.Host）：

  - nil（默认）：完全信任模式，vm.Load 不限制 import，与 v1 能力一致
    （真实环境变量、os/exec、syscall、unsafe 可用，os.Exit 结束进程）。
    只适合运行自己写的页面。
  - 非 nil：安全模式，基准选项取 Yaegi2HostOptions()，先过 Yaegi2CheckOptions
    再 vm.Load。限制级 import、载入期限制、CPU/内存/goroutine/栈/载入时间上限、
    页面自己的环境变量副本，适合运行不受信任的页面。两种模式的页面包生成、
    入口包装、this 包与 Execute/Close 行为完全相同。安全模式不 import yaegi 的
    host 包（它为"宿主忘不了副本"而 import aot/all），Yaegi2HostOptions /
    Yaegi2CheckOptions / Yaegi2HostEnv 复刻了它的默认值与检查。

执行模式（vm.Mode，按 import path 逐个决定，可以同时存在）：

  - interpreted：页面包本身永远是解释执行（v2 只能解释载入的源码）；
    <GoPath>/src 下的第三方包默认也是解释执行。
  - native：真实编译进宿主的实现（没有副本时的标准库默认就是 native）。
    反射看不到解释类型的方法（会走接口包装器）。
  - AOT：编译进宿主的副本，经 reflect 孪生读写解释值，反射能看见页面类型的
    方法与字段。完全信任模式默认关，安全模式在宿主有副本时自动打开。
    优先级：Yaegi2.Modes 的显式设置 > Yaegi2.Native 的隐含 ModeNative > 默认
    （有副本且 AOT 打开时是 AOT，否则标准库 native，其余解释执行）。同一个
    import path 一次载入只能有一种模式；要两种模式并存，分两次载入。

没有 AOT 副本时标准库是真实实现，页面值传到 native 代码时是"原生副本 + 接口
包装器"，边界如下（都有回归测试）：

  - 顶层接口协议照旧：页面类型实现了 fmt.Stringer、error、json.Marshaler、
    sort.Interface 之类，宿主 stdsyms 里的包装器（vm.RegisterWrapper）会让
    fmt.Sprint、json.Marshal、sort.Sort 依旧调用页面的方法。
  - 字段名与结构体 tag 保留：native json 照样按 `json:"n"` 输出。
  - json/xml 里**嵌套值**的方法（结构体字段、切片元素、map 键上的
    MarshalJSON/MarshalXML/GobEncode…）native 调不到——但不会静默错值：
    vm/lostmethods.go 在载入期就拒绝，并直接说"run the plugin in AOT mode"。
  - 靠反射按名字找方法的库（text/template 的 {{.Method}}、net/rpc 的服务方法、
    slog.LogValuer、flag.Value、driver.Valuer/Scanner）是运行期返回错误。

所以 AOT 是"能力/性能"选项，不是"正确性"必需。副本与本宿主 Go 版本不符时
（标准库副本才记录版本），vm 的 aotGate 会按 StaleAOTFallback 退回默认模式
并在 Plugin.Notes 里说明，不会让所有页面载入失败。

并发安全说明（与 v1 一致）：

  - 同一 *Yaegi2 实例在 Parse / ParseFile / ParseText / Close 等写操作期间，
    不得被其他 goroutine 并发调用 Execute。
  - 解析完成后，多个 goroutine 可安全并发调用 Execute：Execute 在入口处通过
    atomic.Pointer 加载运行快照并全程持有，Parse/Close 替换快照不影响本次调用
    （vm.Plugin.Call 本身支持并发调用）。
  - 同一页面的多个实例并发 Parse 会通过页面级互斥锁串行（写盘 + 载入）。
*/

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/456vv/vweb/v3"
	"github.com/456vv/x/vweb_dynamic/yaegi_lib"
	"github.com/traefik/yaegi/v2/vm"
)

const (
	// yaegi2CacheDir 是生成物在 <GoPath>/src 下的根目录名。
	yaegi2CacheDir = "vweb_dynamic"
	// yaegi2PagesDir 是页面包所在目录（相对 yaegi2CacheDir）。
	yaegi2PagesDir = "pages"
	// yaegi2ThisImport 是页面源码里书写模板函数包的名字。
	yaegi2ThisImport = "this"
	// yaegi2ThisPath 是生成并注册的模板函数包的 import path。
	yaegi2ThisPath = yaegi2CacheDir + "/" + yaegi2ThisImport
	// yaegi2PagePkg 是页面包统一改写后的包名（避免 package main 的特殊规则）。
	yaegi2PagePkg = "page"
	// yaegi2EntryPrefix 是入口函数导出包装的名字前缀。
	yaegi2EntryPrefix = "VwebDynamicEntry"
	// yaegi2PageFile 是页面文件名不可用（为空或不是 .go）时的默认文件名。
	yaegi2PageFile = "page.go"
	// yaegi2EntryFile 是生成的入口包装文件名。
	yaegi2EntryFile = "vweb_dynamic_entry.go"
)

// defaultNativeLib 是默认原生库（v1 的 yaegi_lib 符号表）转成的 v2 原生表。
var defaultNativeLib = Yaegi2NativeFromExports(yaegi_lib.Symbols)

// yaegi2Provider 是 vm.Options.SourceProvider：import path -> 内存声明源码。
// 磁盘上找不到源码时，vm 依次问它要声明（声明桩、默认原生库、占位声明）。
type yaegi2Provider func(path string) (string, []byte, bool)

// yaegi2Runtime 是 Parse 成功后发布的不可变运行快照。
type yaegi2Runtime struct {
	plugin    *vm.Plugin
	entryName string            // 标头里的默认入口名（空表示按调用参数推导）
	defEntry  string            // 默认入口函数名（已按 entryname 规整）
	defCall   string            // 默认入口的可调用（导出）函数名，空表示没有该入口
	entries   map[string]string // 页面函数名 -> 可调用（导出）函数名
	pkgPath   string            // 页面包 import path
}

// Yaegi2 动态页面解释器，基于 Yaegi v2（github.com/traefik/yaegi/v2）实现。
type Yaegi2 struct {
	rootPath string // 文件根目录（GoPath）
	pagePath string // 当前页面文件路径
	inited   bool
	m        sync.Mutex

	// Host 为 nil 时用完全信任模式（vm.Load）载入页面；非 nil 时用安全模式
	// 载入：基准选项取 Yaegi2HostOptions()，先过 Yaegi2CheckOptions，再
	// vm.Load，见 Yaegi2Host。与 SetPath 一样，应在 Parse 之前设置，
	// Parse 期间不要并发修改。
	Host *Yaegi2Host

	// Native 声明以原生符号表（宿主编译进来的第三方包）提供的包：Parse 时
	// 自动注册符号表、生成声明桩（目录里已有源码时用真源码）、并把该包设为
	// ModeNative，见 Yaegi2Native。与 Host 一样，应在 Parse 之前设置。
	Native []*Yaegi2Native

	// Modes 追加/覆盖载入模式（例如把某个包固定为 vm.ModeInterp，或给符号表
	// 之外的包指定 vm.ModeNative）。这里的设置优先于 Native 的隐含 ModeNative；
	// 模板函数包（this）始终是 ModeNative。与 Host 一样，应在 Parse 之前设置。
	Modes map[string]vm.Mode

	// cur 原子保存当前运行快照；Execute 在入口处 Load 一次并全程持有。
	cur atomic.Pointer[yaegi2Runtime]
}

// init 初始化进程级的一次性状态：生成 this 包源码并注册原生函数表。
// 全程加锁，消除与 Parse/SetPath 的竞态。
func (T *Yaegi2) init() {
	T.m.Lock()
	defer T.m.Unlock()
	if T.inited {
		return
	}
	T.inited = true
	yaegi2Once.Do(yaegi2InitThis)
}

// ParseText 从字符串解析。name 仅用于生成缓存目录与错误信息里的文件名
// （未 SetPath 时也作为页面路径），内容以 content 为准。
func (T *Yaegi2) ParseText(name, content string) error {
	return T.parse(name, []byte(content))
}

// ParseFile 从文件路径解析
func (T *Yaegi2) ParseFile(p string) error {
	file, err := os.Open(p)
	if err != nil {
		return err
	}
	defer file.Close()
	return T.Parse(file)
}

// SetPath 设置根目录与当前页面路径
func (T *Yaegi2) SetPath(root, page string) {
	T.m.Lock()
	defer T.m.Unlock()
	T.rootPath = root
	T.pagePath = page
}

// Parse 从 Reader 解析模板源码
func (T *Yaegi2) Parse(r io.Reader) error {
	contact, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return T.parse(yaegi2PageFile, contact)
}

// parse 是全部 Parse 入口的流水线。任何一步失败都不修改 cur（旧快照继续可用）。
//
// name 是 ParseText 传入的页面名（未 SetPath 时作为页面路径使用）。
func (T *Yaegi2) parse(name string, src []byte) error {
	T.init()
	if yaegi2ThisErr != nil {
		return yaegi2ThisErr
	}

	// 1) 标头与路径：fileHeaderLine 把头部的 // 注释取走，源码里不再有它们。
	buf := bytes.NewBuffer(src)
	th := parseTemplateHeader(fileHeaderLine(buf))
	root, page := T.paths(name)
	goPath := yaegi2GoPath(root)
	dir, pkgPath := yaegi2PkgDir(goPath, page)

	// 2) 页面包源码：主文件 + file= 引用的文件 + 非导出入口的导出包装。
	files, entries, err := yaegi2Files(root, page, buf.Bytes(), th)
	if err != nil {
		return err
	}

	// 3) 依赖：this 包落盘、原生符号表、载入选项（含安全模式检查）。
	if err := yaegi2WriteThis(goPath); err != nil {
		return err
	}
	nativeModes, provider, err := T.prepareNative(goPath)
	if err != nil {
		return err
	}
	opts, err := T.loadOptions(goPath, dir, nativeModes, provider)
	if err != nil {
		return err
	}

	// 4) 写盘 + 载入：同一页面包目录串行，避免并发 Parse 互相删改文件。
	plugin, err := yaegi2LoadPage(dir, pkgPath, files, opts)
	if err != nil {
		return err
	}
	for _, note := range plugin.Notes {
		log.Printf("yaegi2: %s\n", note)
	}

	// 5) 发布不可变快照：之后的 Execute 全程持有它。
	rt := &yaegi2Runtime{
		plugin:    plugin,
		entryName: th.EntryName,
		entries:   entries,
		pkgPath:   pkgPath,
	}
	rt.defEntry = entryname(th.EntryName, "")
	rt.defCall = entries[rt.defEntry]

	T.m.Lock()
	T.cur.Store(rt)
	T.m.Unlock()
	return nil
}

// paths 取根目录与页面路径的快照：解析全程用局部变量，与 SetPath 并发时不持锁。
func (T *Yaegi2) paths(name string) (root, page string) {
	T.m.Lock()
	root, page = T.rootPath, T.pagePath
	T.m.Unlock()
	if page == "" {
		page = name
	}
	return root, page
}

// loadOptions 组装本次载入的选项。模式优先级：
// 默认（vm 按 AOT/副本决定）< 原生符号表的隐含 ModeNative < Yaegi2.Modes。
// this 包始终是 ModeNative（它没有 AOT 副本，原生包不受 AOT 影响）。
//
// 安全模式在这里就过 Yaegi2CheckOptions：配置不合格时不必写盘，直接失败。
func (T *Yaegi2) loadOptions(goPath, dir string, nativeModes map[string]vm.Mode, provider yaegi2Provider) (vm.Options, error) {
	modes := make(map[string]vm.Mode, len(nativeModes)+len(T.Modes)+1)
	maps.Copy(modes, nativeModes)
	maps.Copy(modes, T.Modes)
	modes[yaegi2ThisPath] = vm.ModeNative

	opts := yaegi2Options(goPath, dir, modes, T.AOT(), provider, T.Host)
	if T.Host == nil {
		return opts, nil
	}
	return opts, Yaegi2CheckOptions(opts)
}

// yaegi2Options 组装载入选项。
//
// h 为 nil：不限制 import（Unrestricted + RealProcess 给出与 Go 相同的标准库，
// os/exec、syscall、unsafe 可用，os.Exit 会结束进程），同时接受 yaegi 宽松语法
// （未使用的变量/import、未使用的表达式值、重复声明）。aot 决定标准库（及版本
// 匹配的第三方包）用 AOT 副本还是真实实现。
//
// h 不为 nil：以 Yaegi2HostOptions() 的安全默认值为基准，再按 Yaegi2Host 覆盖。
// Dir/Root/GoPath/Modes 必须由这里给出：页面包是本进程生成在 <GoPath>/src 下的
// GOPATH 包，this 包是原生包。
func yaegi2Options(goPath, dir string, modes map[string]vm.Mode, aot bool, provider yaegi2Provider,
	h *Yaegi2Host,
) vm.Options {
	if h == nil {
		return vm.Options{
			Dir:                         dir,
			GoPath:                      goPath,
			Root:                        filepath.Join(goPath, "src"),
			AOT:                         aot,
			Modes:                       modes,
			Unrestricted:                true,
			RealProcess:                 true,
			IgnoreSoftErrors:            true,
			IgnoreUnusedExprs:           true,
			IgnoreDuplicateDecls:        true,
			IgnoreInconsistentVendoring: true,
			SourceProvider:              provider,
		}
	}

	opts := Yaegi2HostOptions()
	opts.Dir = dir
	opts.GoPath = goPath
	opts.Root = filepath.Join(goPath, "src")
	opts.AOT = aot
	opts.Modes = modes
	opts.SourceProvider = provider
	opts.UseUnsafe = h.UseUnsafe
	opts.Mounts = h.Mounts
	opts.Stdout = h.Stdout
	opts.Stderr = h.Stderr
	opts.GoPanic = h.GoPanic
	opts.OnMissingEnv = h.OnMissingEnv
	if h.Env != nil { // nil 保持 Yaegi2HostOptions 的空环境；非 nil 时同时设 Sandbox.Env
		yaegi2SetEnv(&opts, h.Env)
	}
	if h.Options != nil {
		h.Options(&opts)
	}
	return opts
}

// yaegi2LoadPage 把页面包写盘并载入。
// 同一页面包目录的写盘与载入串行化：避免并发 Parse 互相删改文件。
func yaegi2LoadPage(dir, pkgPath string, files map[string][]byte, opts vm.Options) (*vm.Plugin, error) {
	lock := yaegi2PageLock(dir)
	lock.Lock()
	defer lock.Unlock()

	if err := yaegi2WriteDir(dir, files); err != nil {
		return nil, err
	}
	return vm.Load(opts, pkgPath)
}

// AOT 决定本次载入是否打开 AOT
//
// AOT 副本只能编译进宿主（aotgen 的输出包在 init 里调 vm.RegisterAOT），所以
// "能不能 AOT"就等于"宿主注册了副本没有"。一个都没有时：
//
//   - 完全信任模式：AOT 无从谈起，直接关掉；
//   - 安全模式：照常运行（标准库用真实实现），不提示——这是本包不带 aot/all
//     之后的正常状态。
func (T *Yaegi2) AOT() bool {
	return T.Host != nil || len(vm.AOTPackages()) > 0
}

// Execute 执行指定入口函数，并将结果写入 out。
// 支持返回 string / []byte / io.Reader / fmt.Stringer / error 等常见类型。
// 若函数返回 (T, error) 且 error 非 nil，则直接返回该 error。
//
// 执行期间持有 cur 的一次快照，Parse/Close 并发切换不影响本次调用。
func (T *Yaegi2) Execute(entryName string, out io.Writer, in ...any) (err error) {
	var ctx context.Context
	if len(in) > 0 {
		if dot, ok := in[0].(vweb.DotContexter); ok {
			ctx = dot.Context()
		}
	}
	return T.ExecuteContext(ctx, entryName, out, in...)
}

// ExecuteContext 与 Execute 相同，但把 ctx 交给页面执行：
// ctx 结束时调用停止（返回 vm.ErrCanceled），用于客户端断开时放弃一次渲染。
// 只有安全模式（Yaegi2.Host 不为 nil 且 Options 打开了 Cancel）才会真的中断；
// 原生代码里的阻塞调用（网络读写等）无法被中断，安全模式的 Budget 上限仍生效。
func (T *Yaegi2) ExecuteContext(ctx context.Context, entryName string, out io.Writer, in ...any) (err error) {
	if out == nil {
		return errors.New("out writer is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	rt := T.cur.Load()
	if rt == nil {
		return errTemplateNotParse
	}

	// 空入口名直接用标头里的默认入口（Parse 时已规整），不必再推导。
	entry, call := rt.defEntry, rt.defCall
	if entryName != "" {
		entry = entryname(rt.entryName, entryName)
		call = rt.entries[entry]
	}
	if call == "" {
		return fmt.Errorf("yaegi2: package %s has no entry function %q", rt.pkgPath, entry)
	}

	retn, err := rt.plugin.Call(ctx, call, in...)
	if err != nil {
		return err
	}
	return yaegi2WriteResult(out, entry, retn)
}

// yaegi2WriteResult 把入口函数的返回值写到 out：
// 最后一个返回值是 error 时优先处理，第一个返回值按 string/[]byte/io.Reader/
// fmt.Stringer 输出。中间的多余返回值只做透传，不做转换。
func yaegi2WriteResult(out io.Writer, entry string, retn []*vm.Object) error {
	switch len(retn) {
	case 0:
		return nil
	case 1:
		v, err := retn[0].Interface()
		if err != nil {
			return err
		}
		if e, ok := v.(error); ok {
			return e // nil error 也算成功
		}
		return yaegi2Output(out, entry, v)
	}

	// 多返回值：先用最后一个（约定的 error）定成败，再输出第一个。
	last, err := retn[len(retn)-1].Interface()
	if err != nil {
		return err
	}
	if e, ok := last.(error); ok && e != nil {
		return e
	}
	first, err := retn[0].Interface()
	if err != nil {
		return err
	}
	return yaegi2Output(out, entry, first)
}

// yaegi2Output 按类型把 v 写到 out。
func yaegi2Output(out io.Writer, entry string, v any) error {
	switch v := v.(type) {
	case nil:
		return nil
	case string:
		_, err := io.WriteString(out, v)
		return err
	case []byte:
		_, err := out.Write(v)
		return err
	case io.Reader:
		_, err := io.Copy(out, v)
		return err
	case fmt.Stringer:
		_, err := io.WriteString(out, v.String())
		return err
	case error:
		return v // 只有返回值不是最后一个时才会到这里
	default:
		// 无法识别的类型仅记录日志，不中断
		log.Printf("yaegi2 call %s returned unrecognized data type(%T)\n", entry, v)
		return nil
	}
}

// Close 关闭解释器：清空运行快照并释放插件（停止页面启动的 goroutine）。
// 已在执行中的 Execute 继续持有旧快照，但插件的关闭可能使其返回 vm.ErrClosed。
func (T *Yaegi2) Close() error {
	T.m.Lock()
	rt := T.cur.Swap(nil)
	T.m.Unlock()
	if rt == nil {
		return nil
	}
	return rt.plugin.Close()
}
