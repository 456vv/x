package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"hash/fnv"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/456vv/vweb/v3"
	"github.com/456vv/x/vweb_dynamic/yaegi_lib"
	"github.com/traefik/yaegi/v2/vm"
)

/*
Yaegi v2 版动态页面执行引擎。

与 Yaegi v1（yaegi.go）的差异，全部来自 v2 的 API 模型：

  - v2 没有 interp.Eval：代码必须先是一个磁盘上的 Go 包，再用 vm.Load 载入。
    因此 Parse 会把页面源码（以及标头 file= 引用的额外文件）写入
    <GoPath>/src/vweb_dynamic/pages/<页面名>/，然后按 GOPATH 模式载入该包。
    页面里的第三方 import 依旧从 <GoPath>/src 解析（与 v1 的 GoPath 一致）。
  - vm.Plugin.Call 只允许调用“导出”的包级函数（token.IsExported）。
    页面里的非导出顶层函数（例如 entryName=main）会被生成导出包装
    VwebDynamicEntryXxx，Execute 通过包装调用入口函数。
  - v1 用 i.Use(yaegiFunc) 注入 "this" 模板函数；v2 用
    vm.RegisterNativePackage + Options.Modes 的 ModeNative 注入。
    同时必须给类型检查器一份 "this" 包的声明，因此 Parse 会生成
    <GoPath>/src/vweb_dynamic/this/this.go（只有声明、没有函数体），
    页面里的 import "this" 会被改写为 import "vweb_dynamic/this"。
  - v2 载入时就执行包的 init 与包级变量初始化（v1 的 Eval 也是）。

与 v1 的已知差异（v2 的限制）：

  - 入口只能是页面包的“包级函数”：v1 的 Eval(entryName) 还能求值任意表达式
    （例如 "pkg.F"、"obj.Method"）。
  - 入口函数不能是可变参数（vm.Plugin.Call 不支持可变参数调用）；
    也不能是泛型函数（无法实例化）。
  - 实参按参数类型严格转换（v1 用 vweb.ExecCall 更宽松）。
  - 页面不能 import 自己的 "this" 包：该名字被保留给模板函数包。
  - 页面包名会被统一改写为 page，因此页面里不要依赖 package main 的特殊规则。

导入（标准库 / 第三方库 / 原生符号表）：

  - 标准库：由 Yaegi v2 内建（stdtypes 给类型、stdsyms 给符号），不需要 v1 的
    stdlib/syscall/unsafe 符号表。默认（Unrestricted + RealProcess）就是真实的
    标准库。例外：expvar、net/http/pprof、testing/quick 需要宿主
    import .../v2/stdsyms/sideeffect，否则载入期报错。
  - 第三方库：默认按源码解释，从 <GoPath>/src/<import path>（或 src/vendor）
    解析，依赖闭包要齐全；不读 go.mod、不下载模块。cgo 包（CgoEnabled=false）
    与只有汇编实现的函数不能跑。
  - 原生符号表（宿主编译进来的包，相当于 v1 的 yaegi_lib）：用 Yaegi2.Native
    声明，Parse 时自动 vm.RegisterNativePackage + 生成声明桩 + 设 ModeNative。
    符号表不提供类型信息，类型检查仍要 <GoPath>/src 下有源码或声明桩；声明桩
    必须与原生类型逐字段对齐（VM 按字段下标取值，顺序错了会静默读到别的字段）。
    安全模式下不允许对"有 AOT 副本的包"用 ModeNative（Yaegi2CheckOptions），
    这种包只能按源码解释。
  - AOT 副本：编译进宿主的副本包（cmd/aotgen 生成，init 里 vm.RegisterAOT）。
    本包不 import 任何副本，因此不带 aot/all 的 14MB 标准库副本；要哪些就在
    宿主里 import 哪些：

        import _ "your/module/aot/github.com/foo/bar"

    注册了副本时，AOT 模式（Yaegi2.AOT，或安全模式）就用它们，没注册的包照旧
    native / interpreted。一个副本都没有时 AOT 自动关闭，标准库用真实实现。
    只生成需要的几个包也完全可以（aotgen 的副本自带对其它副本的 import，缺的
    部分仍是 native）：

        bin/aotgen -o your/module/aot fmt errors encoding/json

    哪些副本真的会被用上：标准库副本只要 Go 版本对得上就生效；第三方库的副本
    还要过 vm 的版本检查（module + 版本 + 源码哈希都要与页面那边的源码一致，
    见 vm/aotsource.go），而本包的页面一律从 <GoPath>/src 以 GOPATH 模式载入，
    那里的包没有模块版本，所以第三方库副本永远退回解释执行——GOPATH 模式下
    能用的 AOT 只有标准库副本。

两种载入模式（Yaegi2.Host）：

  - Yaegi2.Host == nil（默认）：完全信任模式，用 vm.Load 载入。不限制 import，
    与 v1 能力一致（真实环境变量、os/exec、syscall、unsafe 可用，os.Exit 会
    结束进程）。只适合运行自己写的页面。
  - Yaegi2.Host != nil：安全模式，基准选项取 Yaegi2HostOptions()，先过
    Yaegi2CheckOptions 再用 vm.Load 载入。限制级 import、载入期限制、CPU/
    内存/goroutine/栈/载入时间上限、页面自己的环境变量副本。适合运行不受信任
    的页面：死循环以 vm.ErrBudget 结束，os.Exit 变成 panic，os/exec 不可用，
    环境变量默认一个也不给（见 Yaegi2Host）。两种模式下页面包的生成、入口
    包装、this 包、Execute/ExecuteContext/Close 的行为完全相同。
    安全模式不再 import github.com/traefik/yaegi/v2/host（它为了"宿主忘不了
    副本"而 import aot/all，会把标准库与若干第三方库的 AOT 副本编进宿主，
    windows/amd64 实测约 +14MB）；Yaegi2HostOptions / Yaegi2CheckOptions /
    Yaegi2HostEnv 复刻了它的默认值与检查，AOT 副本改成按需，见上面"AOT 副本"。

执行模式（vm.Mode，按 import path 逐个决定，可以同时存在）：

  - interpreted：页面包本身永远是解释执行（v2 只能解释载入的源码）；源码在
    <GoPath>/src 下的第三方包默认也是解释执行。
  - native：真实编译进宿主的实现。标准库在没有副本时默认就是 native；
    第三方包用 Yaegi2.Native 声明（符号表 + 声明桩）或 Yaegi2.Modes 指定
    vm.ModeNative 时是 native。反射看不到解释类型的方法（会走接口包装器）。
  - AOT：编译进宿主的副本，经 reflect 孪生读写解释值，反射能看见页面类型的
    方法与字段。副本必须编译进宿主（见上面"AOT 副本"）；完全信任模式用
    Yaegi2.AOT 打开（默认关），安全模式在宿主有副本时自动打开。
    GOPATH 里找到的第三方包没有模块版本，永远解释，用不上 AOT 副本
    （vm 的副本版本检查要求 module + 版本 + 源码哈希都匹配）。

  优先级：Yaegi2.Modes 的显式设置 > Yaegi2.Native 的隐含 ModeNative > 默认
  （有副本且 AOT 打开时是 AOT，否则标准库 native，其余解释执行）。同一个
  import path 在一次载入里只能有一种模式；要两种模式并存，分两次载入
  （两个 *Yaegi2 实例）。

没有 AOT 副本时标准库是真实实现，页面值传到 native 代码时是"原生副本 + 接口
包装器"，实测的边界（都有回归测试）：

  - 顶层接口协议照旧工作：页面类型实现了 fmt.Stringer、error、json.Marshaler、
    sort.Interface 之类，宿主 stdsyms 里的包装器（vm.RegisterWrapper）会把页面
    值包成实现该接口的原生类型——fmt.Sprint 仍调用页面的 String()、json.Marshal
    仍调用 MarshalJSON、sort.Sort 仍调用 Len/Less/Swap
    （Test_Yaegi2_Host_NativeStdlib）。
  - 字段名与结构体 tag 保留：native json 照样按 `json:"n"` 输出
    （Test_Yaegi2_Host_NativeKeepsTags）。
  - json/xml 里**嵌套值**的方法（结构体字段、切片元素、map 键上的 MarshalJSON/
    MarshalXML/GobEncode…）native 调不到——但 yaegi v2 不会静默错值：
    vm/lostmethods.go 在**载入期**就拒绝，并直接说"run the plugin in AOT mode"
    （Test_Yaegi2_Host_NativeLostMethod）。
  - 靠反射按名字找方法的库（text/template 的 {{.Method}}、net/rpc 的服务方法、
    slog.LogValuer、flag.Value、driver.Valuer/Scanner）是**运行期返回错误**，
    不是错值（Test_Yaegi2_Host_NativeStdlibReflect）。

所以 AOT 是"能力/性能"选项，不是"正确性"必需：不带副本时危险路径会被 yaegi 自己
拦住。页面只返回 string/[]byte、不把这些类型交给 json/xml 的嵌套位置时，完全
不需要 AOT。真需要时用 aotgen 只生成那几个包（不必全量，按 import path 一个个来），
体积是 aot/all 的零头：

    go build -o bin/aotgen ./cmd/aotgen
    bin/aotgen -o your/module/aot fmt errors encoding/json

副本与本宿主 Go 版本不符时（标准库副本才记录版本），vm 的 aotGate 会按
StaleAOTFallback 退回默认模式并在 Plugin.Notes 里说明，不会让所有页面载入失败。

并发安全说明（与 v1 一致）：

  - 同一 *Yaegi2 实例在 Parse / ParseFile / ParseText / Close 等写操作期间，
    不得被其他 goroutine 并发调用 Execute。
  - 解析完成后，多个 goroutine 可安全并发调用 Execute：Execute 在入口处通过
    atomic.Pointer 加载运行快照并全程持有，Parse/Close 替换快照不影响本次调用
    （vm.Plugin.Call 本身支持并发调用）。
  - 同一页面的多个实例并发 Parse 会通过页面级互斥锁串行（写盘 + 载入）。
*/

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

var (
	yaegi2Once    sync.Once
	yaegi2ThisSrc string // 生成的 this 包源码
	yaegi2ThisErr error

	yaegi2Locks    sync.Map // 页面包目录 -> *sync.Mutex
	yaegi2ThisLock sync.Mutex

	defaultNativeLib = Yaegi2NativeFromExports(yaegi_lib.Symbols)
)

// yaegi2Runtime 是 Parse 成功后发布的不可变运行快照。
type yaegi2Runtime struct {
	plugin    *vm.Plugin
	entryName string            // 标头里的默认入口函数名
	entries   map[string]string // 页面函数名 -> 可调用（导出）函数名
	dir       string            // 页面包目录
	pkgPath   string            // 页面包 import path
}

// Yaegi2Host 配置 Yaegi v2 的安全模式（本包的 Yaegi2HostOptions +
// Yaegi2CheckOptions，等价于 yaegi v2 host 包但不需要 aot/all），
// 用于运行不受信任的页面：载入期限制、资源上限、页面自己的环境变量副本。
//
// 零值即可用：全部取 Yaegi2HostOptions() 的安全默认值。与完全信任模式
// （Yaegi2.Host 为 nil）相比，页面：
//
//   - 不能 import os/exec、plugin、net/http/cgi、go/build、go/importer、
//     net/http/pprof、go/types，以及标准库的 internal 包；
//   - import unsafe 与 syscall 需要 UseUnsafe（syscall 只给只读子集）；
//   - os.Exit、log.Fatal* 不再结束宿主进程，而是 panic（可 recover）；
//   - 有自己的环境变量副本：os.Setenv 只改自己的副本，os.Getenv 看不到
//     没有传给它的变量（Env）；
//   - 有 CPU（Budget/BudgetRate）、内存（MaxMemory）、goroutine
//     （MaxGoroutines）、栈（MaxStack）、载入时间（LoadTimeout）上限：
//     `for {}` 以 vm.ErrBudget 结束，不再拖死宿主；
//   - 标准库按真实实现（native）执行，除非宿主注册了它的 AOT 副本
//     （见 Yaegi2.AOT 与 Yaegi2AOTCopies）。
//
// 它不改变页面包的生成、入口包装、this 模板函数包，也不改变
// Execute/Close 的行为。
type Yaegi2Host struct {
	// Env 是页面可见的环境变量（"key=value"）。
	// nil 表示一个也不给：页面里 os.Getenv 一律得到 ""（Yaegi2HostOptions 的
	// 安全默认值）。要与 v1 一致用 Yaegi2HostEnv()（宿主全部环境变量）；
	// 只放行需要的变量用 Yaegi2EnvFilter([]string{"FOO"}, []string{"OIDC_"})。
	Env []string

	// UseUnsafe 允许页面 import unsafe 与 syscall。syscall 只给只读子集：
	// 进程号、用户/组、页大小、时间，以及它自己环境变量副本上的
	// Getenv/Environ；其余系统调用在载入期被拒绝。
	UseUnsafe bool

	// Mounts 限定页面能按路径访问的目录（os、io/ioutil、path/filepath、
	// os.DirFS、http.Dir、os.OpenRoot 的路径参数）；越界的路径返回
	// fs.ErrPermission。nil 表示不限制目录（但页面拿不到宿主的文件描述符）。
	Mounts []vm.Mount

	// Stdout、Stderr 接收页面写到 os.Stdout、os.Stderr 的内容。
	// nil 表示由 vm 给页面一份宿主文件的副本（与 yaegi 一致）。
	Stdout io.Writer
	Stderr io.Writer

	// GoPanic 接收页面后台 goroutine 里的 panic，包括 vm.ErrBudget 与
	// vm.ErrStackOverflow；nil 时由 vm 自己记录。
	GoPanic func(r any)

	// OnMissingEnv 在页面读取一个没有传给它的环境变量时被调用：只给变量名，
	// 不给值，用于提示“页面读了 FOO，但 Env 里没有”。
	OnMissingEnv func(name string)

	// Options 在 Yaegi2HostOptions() 之上做最后的修改，用于设置上面没有列出
	// 的选项（Sandbox、FileMapping、RecoverHandler，以及 Budget、MaxMemory
	// 等上限的数值）。打开 Cancel 后，ExecuteContext 的 ctx 结束会中断页面
	// 执行（返回 vm.ErrCanceled）。修改后的选项仍要过 Yaegi2CheckOptions：
	// 例如把 Unrestricted 或 RealProcess 打开会让 Parse 直接失败
	// （*Yaegi2CheckError）。
	Options func(opts *vm.Options)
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

// init 初始化内部状态（全程加锁，消除竞态）。
// 只做一次：生成 this 包源码，并把原生函数表注册进 Yaegi v2。
func (T *Yaegi2) init() {
	T.m.Lock()
	defer T.m.Unlock()

	if T.inited {
		return
	}
	T.inited = true

	yaegi2Once.Do(func() {
		yaegi2ThisSrc, yaegi2ThisErr = yaegi2GenThis(TemplateFunc)
		if yaegi2ThisErr != nil {
			return
		}
		// 内置函数：页面 import "this"（改写为 yaegi2ThisPath）时，
		// 类型来自生成的声明，运行期调用走这张原生函数表。
		funcs := make(map[string]reflect.Value, len(TemplateFunc))
		for name, fn := range TemplateFunc {
			funcs[name] = reflect.ValueOf(fn)
		}
		vm.RegisterNativePackage(&vm.Package{
			Path:  yaegi2ThisPath,
			Funcs: funcs,
		})
	})

	T.Native = append(T.Native, defaultNativeLib...)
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

func (T *Yaegi2) setHeaderLine(buf *bytes.Buffer) templateHeader {
	l := fileHeaderLine(buf)
	return parseTemplateHeader(l)
}

// Parse 从 Reader 解析模板源码
func (T *Yaegi2) Parse(r io.Reader) (err error) {
	contact, err := io.ReadAll(r)
	if err != nil {
		return err
	}

	return T.parse("page.go", contact)
}

// parse 核心解析逻辑：生成页面包 -> 写盘 -> vm.Load -> 发布快照。
// 失败时不修改 cur（保留旧快照）。
//
// name 是 ParseText 传入的页面名（未 SetPath 时作为页面路径使用）。
func (T *Yaegi2) parse(name string, src []byte) error {
	T.init()
	if yaegi2ThisErr != nil {
		return yaegi2ThisErr
	}

	buf := bytes.NewBuffer(src)
	th := T.setHeaderLine(buf)

	// 读取路径快照，解析全程使用局部变量（与 SetPath 并发时不需持锁）。

	T.m.Lock()
	root, page := T.rootPath, T.pagePath
	T.m.Unlock()
	if page == "" {
		page = name
	}
	goPath := yaegi2GoPath(root)

	// 组装页面包的全部源文件（统一包名、改写 this 的 import）。
	// files 是页头导入的文件源码
	// entries 是页头导入文件的不可导出符号转可导出符号
	files, entries, err := yaegi2Files(root, page, buf.Bytes(), th)
	if err != nil {
		return err
	}

	dir, pkgPath := yaegi2PkgDir(goPath, page)

	// this 包（页面依赖）先落盘；内容不变时不会重写。
	// 该包在所有页面之间共享，用单独的锁串行化写入。
	yaegi2ThisLock.Lock()
	err = yaegi2WriteDir(filepath.Join(goPath, "src", filepath.FromSlash(yaegi2ThisPath)), map[string][]byte{yaegi2ThisImport + ".go": []byte(yaegi2ThisSrc)})
	yaegi2ThisLock.Unlock()
	if err != nil {
		return err
	}

	// 原生符号表提供的包（Yaegi2.Native）：注册符号表 + 准备内存声明源码，
	// 并得到这些包需要的 ModeNative。必须在载入页面之前完成。
	nativeModes, sourceProvider, err := T.prepareNative(goPath)
	if err != nil {
		return err
	}
	modes := make(map[string]vm.Mode, len(T.Modes)+len(nativeModes))
	for p, m := range nativeModes {
		modes[p] = m
	}
	for p, m := range T.Modes { // 显式设置优先于 Native 的隐含值
		modes[p] = m
	}

	// 同一页面包目录的写盘与载入串行化：避免并发 Parse 互相删改文件。
	lock := yaegi2PageLock(dir)
	lock.Lock()
	defer lock.Unlock()

	if err := yaegi2WriteDir(dir, files); err != nil {
		return err
	}

	aot := T.yaegi2AOT()
	plugin, err := yaegi2Load(goPath, dir, pkgPath, T.Host, modes, aot, sourceProvider)
	if err != nil {
		return err
	}

	for _, note := range plugin.Notes {
		log.Printf("yaegi2: %s\n", note)
	}

	T.m.Lock()
	T.cur.Store(&yaegi2Runtime{
		plugin:    plugin,
		entryName: th.EntryName,
		entries:   entries,
		dir:       dir,
		pkgPath:   pkgPath,
	})
	T.m.Unlock()
	return nil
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
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	rt := T.cur.Load()
	if rt == nil {
		return errTemplateNotParse
	}

	entryName = entryname(rt.entryName, entryName)
	callName, ok := rt.entries[entryName]
	if !ok {
		return fmt.Errorf("yaegi2: package %s has no entry function %q", rt.pkgPath, entryName)
	}

	retn, err := rt.plugin.Call(ctx, callName, in...)
	if err != nil {
		return err
	}
	if len(retn) == 0 {
		return nil
	}

	// 取各返回值的原生形态；最后一个返回值是 error 时优先处理。
	vals := make([]any, len(retn))
	for i, o := range retn {
		if vals[i], err = o.Interface(); err != nil {
			return err
		}
	}

	last := vals[len(vals)-1]
	if e, ok := last.(error); ok {
		if e != nil {
			return e
		}
		// 唯一返回值且为 nil error，直接成功
		if len(vals) == 1 {
			return nil
		}
	}

	// 取第一个有效返回值进行输出
	rv := vals[0]
	if rv == nil {
		return nil
	}
	switch v := rv.(type) {
	case string:
		_, err = io.WriteString(out, v)
	case []byte:
		_, err = out.Write(v)
	case io.Reader:
		_, err = io.Copy(out, v)
	case fmt.Stringer:
		_, err = io.WriteString(out, v.String())
	case error:
		// 已在上方处理，此处仅兜底
		if v != nil {
			return v
		}
	default:
		// 无法识别的类型仅记录日志，不中断
		log.Printf("yaegi2 call %s returned unrecognized data type(%s)\n", entryName, reflect.TypeOf(rv).String())
	}
	return err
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

// ---- 内部实现 ----

// yaegi2GoPath 返回 GOPATH 根目录：优先使用 SetPath 设置的根目录，
// 未设置时使用进程级临时目录（此时页面只能 import 标准库）。
func yaegi2GoPath(root string) string {
	if root != "" {
		return root
	}
	return filepath.Join(os.TempDir(), "vweb_dynamic_yaegi2_"+strconv.Itoa(os.Getpid()))
}

// yaegi2PkgDir 计算页面包目录与 import path。
func yaegi2PkgDir(goPath, page string) (dir, pkgPath string) {
	name := yaegi2PageName(page)
	pkgPath = yaegi2CacheDir + "/" + yaegi2PagesDir + "/" + name
	dir = filepath.Join(goPath, "src", filepath.FromSlash(pkgPath))
	return dir, pkgPath
}

// yaegi2PageName 由页面路径生成稳定、合法的目录名：
// 可读前缀（小写字母数字下划线）+ 路径哈希，避免不同页面相互覆盖。
func yaegi2PageName(page string) string {
	h := fnv.New32a()
	h.Write([]byte(filepath.ToSlash(filepath.Clean(page))))

	var b strings.Builder
	for _, r := range filepath.ToSlash(filepath.Clean(page)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A')) // 统一小写，避免大小写不敏感文件系统冲突
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_.")
	if len(s) > 40 {
		s = s[len(s)-40:]
	}
	if s == "" {
		s = "page"
	}
	return s + "_" + fmt.Sprintf("%08x", h.Sum32())
}

// yaegi2PageLock 返回页面包目录对应的互斥锁。
func yaegi2PageLock(dir string) *sync.Mutex {
	v, _ := yaegi2Locks.LoadOrStore(dir, new(sync.Mutex))
	return v.(*sync.Mutex)
}

// yaegi2Files 组装页面包的全部源文件（文件名 -> 内容），
// 同时返回入口函数映射（页面函数名 -> 可调用函数名）。
func yaegi2Files(root, page string, pageSrc []byte, th templateHeader) (map[string][]byte, map[string]string, error) {
	srcs := make([]*yaegi2File, 0, len(th.File)+1)

	// 主页面文件：沿用页面文件名，让 vm 的类型错误指向用户能识别的文件名
	pageName := yaegi2GoFileName(page)
	f, err := yaegi2Parse(pageName, pageSrc)
	if err != nil {
		return nil, nil, err
	}
	srcs = append(srcs, f)

	// 标头 file= 引用的额外文件（路径解析规则与 v1 一致）
	dir := filepath.Dir(page)
	for i, name := range th.File {
		var p string
		if path.IsAbs(name) {
			p = filepath.Join(root, name)
		} else {
			p = filepath.Join(root, dir, name)
		}
		p = filepath.Clean(p)

		contact, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, err
		}
		extraName := fmt.Sprintf("extra_%02d_%s", i, yaegi2GoFileName(p))
		f, err := yaegi2Parse(extraName, contact)
		if err != nil {
			return nil, nil, err
		}
		srcs = append(srcs, f)
	}

	// 入口函数导出包装（vm.Plugin.Call 只能调用导出函数）
	entrySrc, entries, err := yaegi2EntryWrappers(srcs)
	if err != nil {
		return nil, nil, err
	}

	files := make(map[string][]byte, len(srcs)+1)
	for _, f := range srcs {
		out, err := f.rewrite()
		if err != nil {
			return nil, nil, err
		}
		files[f.name] = out
	}
	if len(entrySrc) > 0 {
		files[yaegi2EntryFile] = []byte(entrySrc)
	}
	return files, entries, nil
}

// yaegi2GoFileName 返回一个 go/build 会读取的 .go 文件名：
// 必须以 .go 结尾，且不能以 "." 或 "_" 开头（否则 go/build 忽略该文件）。
func yaegi2GoFileName(page string) string {
	name := filepath.Base(page)
	for strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		name = name[1:]
	}

	if name == "" || name == ".go" || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return yaegi2PageFile
	}
	return name
}

// yaegi2AOT 决定本次载入是否打开 AOT
//
// AOT 副本只能编译进宿主（aotgen 的输出包在 init 里调 vm.RegisterAOT），所以
// "能不能 AOT" 就等于 "宿主注册了副本没有"。一个都没有时：
//
//   - 完全信任模式：AOT 无从谈起，直接关掉；
//   - 安全模式：host 包会以"没有副本"直接报错，这里改成照常运行（标准库用
//     真实实现），不提示——这是本包不带 aot/all 之后的正常状态。
func (T *Yaegi2) yaegi2AOT() bool {
	return len(vm.AOTPackages()) > 0 || T.Host != nil
}

// yaegi2Load 载入页面包。
//
// h 为 nil 时是完全信任模式（vm.Load，能力与 v1 一致），否则是安全模式：
// 基准选项取 Yaegi2HostOptions()，先过 Yaegi2CheckOptions（Yaegi2Host.Options
// 改过之后也要过），再用 vm.Load。两条路径都用 vm.Load——host 包除了这套默认值
// 与检查之外没有别的逻辑，而它顺带 import 了 aot/all（+14MB）。
//
// modes 是 Yaegi2.Native / Yaegi2.Modes 给出的额外载入模式；aot 是本次是否
// 使用已注册的 AOT 副本（见 Yaegi2.yaegi2AOT）。
func yaegi2Load(goPath, dir, pkgPath string, h *Yaegi2Host, modes map[string]vm.Mode, aot bool,
	sourceProvider func(string) (string, []byte, bool)) (*vm.Plugin, error) {
	opts := yaegi2Options(goPath, dir, h, modes, aot, sourceProvider)
	if h != nil {
		if err := Yaegi2CheckOptions(opts); err != nil {
			return nil, err
		}
	}
	return vm.Load(opts, pkgPath)
}

// yaegi2Options 组装载入选项。
//
// h 为 nil：不限制 import（Unrestricted + RealProcess 给出与 Go 相同的标准库，
// os/exec、syscall、unsafe 可用，os.Exit 会结束进程），同时接受 yaegi 宽松语法
// （未使用的变量/import、未使用的表达式值、重复声明）。aot 决定标准库（及版本
// 匹配的第三方包）用 AOT 副本还是真实实现。
//
// h 不为 nil：以 Yaegi2HostOptions() 的安全默认值为基准（限制级 import、
// 载入期限制、资源上限、空环境变量），再按 Yaegi2Host 覆盖。Dir/Root/GoPath/
// Modes 必须由这里给出：页面包是本进程生成在 <GoPath>/src 下的 GOPATH 包，
// this 包是原生包。
//
// modes 里的条目追加在 this 之后（this 始终是 ModeNative，它没有 AOT 副本，
// 原生包不受 AOT 模式影响）。
func yaegi2Options(goPath, dir string, h *Yaegi2Host, modes map[string]vm.Mode, aot bool,
	sourceProvider func(string) (string, []byte, bool)) vm.Options {
	allModes := make(map[string]vm.Mode, len(modes)+1)
	for p, m := range modes {
		allModes[p] = m
	}
	allModes[yaegi2ThisPath] = vm.ModeNative

	if h == nil {
		return vm.Options{
			Dir:                         dir,
			GoPath:                      goPath,
			Root:                        filepath.Join(goPath, "src"),
			AOT:                         aot,
			Modes:                       allModes,
			Unrestricted:                true,
			RealProcess:                 true,
			IgnoreSoftErrors:            true,
			IgnoreUnusedExprs:           true,
			IgnoreDuplicateDecls:        true,
			IgnoreInconsistentVendoring: true,
			SourceProvider:              sourceProvider,
		}
	}

	opts := Yaegi2HostOptions()
	opts.Dir = dir
	opts.GoPath = goPath
	opts.Root = filepath.Join(goPath, "src")
	opts.AOT = aot
	opts.Modes = allModes
	opts.SourceProvider = sourceProvider
	opts.UseUnsafe = h.UseUnsafe
	opts.Mounts = h.Mounts
	opts.Stdout = h.Stdout
	opts.Stderr = h.Stderr
	opts.GoPanic = h.GoPanic
	opts.OnMissingEnv = h.OnMissingEnv
	// nil 保持 Yaegi2HostOptions 的空环境；非 nil 时同时设置 Sandbox.Env。
	if h.Env != nil {
		yaegi2SetEnv(&opts, h.Env)
	}
	if h.Options != nil {
		h.Options(&opts)
	}
	return opts
}

// yaegi2WriteDir 把文件写入目录：先删除目录内本次不再生成的 .go 文件，
// 内容未变化的文件不重写（减少不必要的 mtime 变化）。
func yaegi2WriteDir(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") {
			continue
		}
		if _, ok := files[ent.Name()]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(dir, ent.Name())); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := filepath.Join(dir, name)
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, files[name]) {
			continue
		}
		if err := os.WriteFile(p, files[name], 0o666); err != nil {
			return err
		}
	}
	return nil
}

// yaegi2File 是一个待写入页面包的源文件（保留 AST 与位置，便于改写源码）。
type yaegi2File struct {
	name string // 写入缓存的文件名
	src  []byte // 原始源码
	fset *token.FileSet
	file *ast.File
}

func yaegi2Parse(name string, src []byte) (*yaegi2File, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	return &yaegi2File{name: name, src: src, fset: fset, file: f}, nil
}

// offset 返回 pos 在源码中的字节偏移
func (f *yaegi2File) offset(p token.Pos) int {
	return f.fset.Position(p).Offset
}

// endOf 返回结束位置（含）之后的位置，用于取 [from, to) 的源码文本。
func (f *yaegi2File) endOf(p token.Pos) token.Pos {
	return p + 1
}

// text 返回 [from, to) 的源码文本
func (f *yaegi2File) text(from, to token.Pos) (string, error) {
	i, j := f.offset(from), f.offset(to)
	if i < 0 || j < i || j > len(f.src) {
		return "", fmt.Errorf("yaegi2: %s: invalid source range", f.name)
	}
	return string(f.src[i:j]), nil
}

// rewrite 统一包名，并把 import "this" 指向生成的模板函数包。
func (f *yaegi2File) rewrite() ([]byte, error) {
	type repl struct {
		from, to int
		text     string
	}
	var reps []repl

	// 包名不是page，改为page。不用main，因为 main 包不能被 import。
	if f.file.Name != nil && f.file.Name.Name != yaegi2PagePkg {
		reps = append(reps, repl{f.offset(f.file.Name.Pos()), f.offset(f.file.Name.End()), yaegi2PagePkg})
	}
	for _, spec := range f.file.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err == nil && p == yaegi2ThisImport {
			reps = append(reps, repl{f.offset(spec.Path.Pos()), f.offset(spec.Path.End()), strconv.Quote(yaegi2ThisPath)})
		}
	}
	if len(reps) == 0 {
		return f.src, nil
	}

	sort.Slice(reps, func(i, j int) bool { return reps[i].from < reps[j].from })

	var b strings.Builder
	b.Grow(len(f.src))
	last := 0
	for _, r := range reps {
		if r.from < last || r.to < r.from || r.to > len(f.src) {
			return nil, fmt.Errorf("yaegi2: %s: cannot rewrite source", f.name)
		}
		b.Write(f.src[last:r.from])
		b.WriteString(r.text)
		last = r.to
	}
	b.Write(f.src[last:])
	return []byte(b.String()), nil
}

// yaegi2EntryWrappers 为页面里的非导出顶层函数生成导出包装，
// 返回包装源码（无包装时为空）与 页面函数名 -> 可调用函数名 的映射。
func yaegi2EntryWrappers(srcs []*yaegi2File) (string, map[string]string, error) {
	// 包级声明名集合：包装名不能与已有声明冲突
	declared := make(map[string]bool)
	for _, f := range srcs {
		for _, d := range f.file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					// func (t T) m() {} 跳过（有 Recv）
					// func parse() {}
					declared[d.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						declared[s.Name.Name] = true
					case *ast.ValueSpec:
						for _, n := range s.Names {
							declared[n.Name] = true
						}
					}
				}
			}
		}
	}

	var (
		body    strings.Builder
		entries = make(map[string]string)
	)
	for _, f := range srcs {
		for _, d := range f.file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			name := fn.Name.Name
			// init 不能作为值引用；泛型函数无法被 vm.Plugin.Call 实例化。
			if name == "_" || name == "init" || fn.Type.TypeParams != nil {
				continue
			}
			if token.IsExported(name) {
				entries[name] = name
				continue
			}

			wrapper := yaegi2EntryPrefix + yaegi2UpperFirst(name)
			for declared[wrapper] {
				wrapper += "_"
			}
			declared[wrapper] = true

			src, err := f.wrapper(fn, wrapper)
			if err != nil {
				return "", nil, err
			}
			body.WriteString(src)
			body.WriteString("\n\n")
			entries[name] = wrapper
		}
	}
	if body.Len() == 0 {
		return "", entries, nil
	}

	head := "// Code generated by vweb_dynamic for Yaegi v2. DO NOT EDIT.\n\npackage " + yaegi2PagePkg + "\n\n"
	out, err := format.Source([]byte(head + body.String()))
	if err != nil {
		return "", nil, fmt.Errorf("yaegi2: format entry wrappers: %w", err)
	}
	return string(out), entries, nil
}

// wrapper 生成 fn 的导出包装函数源码（签名与 fn 一致）。
func (f *yaegi2File) wrapper(fn *ast.FuncDecl, name string) (string, error) {
	var (
		parts   []string
		args    []string
		results string
		anon    int
	)

	if params := fn.Type.Params; params != nil {
		for _, field := range params.List {
			typeText, err := f.text(field.Type.Pos(), field.Type.End())
			if err != nil {
				return "", fmt.Errorf("yaegi2: %s: cannot read the type of the parameters of %s", f.name, fn.Name.Name)
			}
			if len(field.Names) == 0 {
				parts = append(parts, "_ "+typeText) // 兜底
				continue
			}
			_, variadic := field.Type.(*ast.Ellipsis)
			names := make([]string, 0, len(field.Names))
			for _, n := range field.Names {
				nm := n.Name
				if nm == "_" {
					nm = "a" + strconv.Itoa(anon)
					anon++
				}
				names = append(names, nm)
				if variadic {
					nm += "..."
				}
				args = append(args, nm)
			}
			parts = append(parts, strings.Join(names, ", ")+" "+typeText)
		}
	}

	if res := fn.Type.Results; res != nil && len(res.List) > 0 {
		from, to := res.Pos(), res.End()
		if res.Opening.IsValid() {
			from, to = res.Opening, f.endOf(fn.Type.Results.Closing)
		}
		s, err := f.text(from, to)
		if err != nil {
			return "", fmt.Errorf("yaegi2: %s: cannot read the results of %s", f.name, fn.Name.Name)
		}
		results = " " + s
	}

	call := fn.Name.Name + "(" + strings.Join(args, ", ") + ")"
	if results != "" {
		call = "return " + call
	}
	return "func " + name + "(" + strings.Join(parts, ", ") + ")" + results + " { " + call + " }", nil
}

// yaegi2UpperFirst 把标识符首字母改为大写（用于导出包装名）。
func yaegi2UpperFirst(name string) string {
	r := []rune(name)
	if len(r) == 0 {
		return name
	}
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// yaegi2GenThis 由模板函数集生成 "this" 包源码。
//
// Yaegi v2 的类型检查器需要真实的声明，因此这里把每个函数的签名打印成
// 没有函数体的 Go 声明（等价于汇编实现），运行期由
// vm.RegisterNativePackage 注册的原生函数表提供实现。
func yaegi2GenThis(funcs map[string]any) (string, error) {
	names := make([]string, 0, len(funcs))
	for name := range funcs {
		names = append(names, name)
	}
	sort.Strings(names)

	p := &yaegi2TypePrinter{imports: map[string]string{}, used: map[string]string{}}
	decls := make([]string, 0, len(names))
	for _, name := range names {
		t := reflect.TypeOf(funcs[name])
		if t == nil || t.Kind() != reflect.Func {
			return "", fmt.Errorf("yaegi2: this.%s is not a function", name)
		}
		d, err := p.decl(name, t)
		if err != nil {
			return "", fmt.Errorf("yaegi2: this.%s: %w", name, err)
		}
		decls = append(decls, d)
	}

	var b strings.Builder
	b.WriteString("// Code generated by vweb_dynamic for Yaegi v2. DO NOT EDIT.\n\n")
	b.WriteString("package " + yaegi2ThisImport + "\n")
	b.WriteString(p.importBlock())
	b.WriteString("\n")
	for _, d := range decls {
		b.WriteString(d + "\n")
	}

	src, err := format.Source([]byte(b.String()))
	if err != nil {
		return "", fmt.Errorf("yaegi2: format this package: %w", err)
	}
	return string(src), nil
}

// yaegi2PkgBase 返回 import path 的默认包名（最后一段）。
func yaegi2PkgBase(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// yaegi2TypePrinter 把 reflect.Type 打印成 Go 类型表达式，并收集需要的 import。
type yaegi2TypePrinter struct {
	imports  map[string]string // import path -> 别名
	used     map[string]string // 别名 -> import path
	pkgNames map[string]string // import path -> 实际包名（reflect 类型前缀）
	// selfs 是"目标包"的 import path 集合：这些包的类型打印成裸名字。
	// 生成声明桩时，符号表里的类型可能来自宿主的包路径，与页面 import 的
	// 路径不同，两个都要算作自己。
	selfs map[string]bool
	// known 是符号表里已声明的类型名；forward 是打印时遇到、但表里没有的
	// 未导出同包类型（如 yaml.Decoder 的 *parser），最后补一个占位声明。
	known   map[string]bool
	forward map[string]bool
	warns   []string // 打印过程中的降级说明（不可命名的类型等）

	// available 报告某个 import path 是否已有源码/声明来源；返回 false
	// 且 missing 非 nil 时，把外部类型收集起来，稍后生成最小占位声明包。
	available func(string) bool
	missing   *yaegi2PlaceholderSet
}

// warnf 记录一条降级说明。
func (p *yaegi2TypePrinter) warnf(format string, args ...any) {
	p.warns = append(p.warns, fmt.Sprintf(format, args...))
}

// alias 返回 path 的包别名（必要时加下划线避免冲突）。
func (p *yaegi2TypePrinter) alias(path string) string {
	if a, ok := p.imports[path]; ok {
		return a
	}
	name := p.pkgNames[path]
	if name == "" {
		name = yaegi2PkgBase(path)
	}
	var b strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	a := b.String()
	if a == "" || a[0] >= '0' && a[0] <= '9' {
		a = "pkg" + a
	}
	for {
		if old, ok := p.used[a]; !ok || old == path {
			break
		}
		a += "_"
	}
	p.imports[path] = a
	p.used[a] = path
	return a
}

// decl 打印一个没有函数体的函数声明。
func (p *yaegi2TypePrinter) decl(name string, t reflect.Type) (string, error) {
	var b strings.Builder
	b.WriteString("func " + name + "(")
	for i := 0; i < t.NumIn(); i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("a" + strconv.Itoa(i) + " ")
		if t.IsVariadic() && i == t.NumIn()-1 {
			e, err := p.typ(t.In(i).Elem())
			if err != nil {
				return "", err
			}
			b.WriteString("..." + e)
			continue
		}
		e, err := p.typ(t.In(i))
		if err != nil {
			return "", err
		}
		b.WriteString(e)
	}
	b.WriteString(")")

	switch t.NumOut() {
	case 0:
	case 1:
		e, err := p.typ(t.Out(0))
		if err != nil {
			return "", err
		}
		b.WriteString(" " + e)
	default:
		b.WriteString(" (")
		for i := 0; i < t.NumOut(); i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			e, err := p.typ(t.Out(i))
			if err != nil {
				return "", err
			}
			b.WriteString(e)
		}
		b.WriteString(")")
	}
	return b.String(), nil
}

// typ 打印类型 t。
func (p *yaegi2TypePrinter) typ(t reflect.Type) (string, error) {
	if t == nil {
		return "any", nil
	}
	// 命名类型：带包路径的加包别名，内建命名类型（error 等）直接使用名字
	if name := t.Name(); name != "" {
		// 泛型实例：reflect 的 Name 形如 "Seq2[github.com/x/y.Result]"，里面是
		// 完整 import path，必须逐个换成别名（目标包自己的去掉）。
		if i := strings.IndexByte(name, '['); i > 0 {
			base, args := name[:i], name[i+1:len(name)-1]
			qual := ""
			if pkg := t.PkgPath(); pkg != "" && !p.selfs[pkg] {
				qual = p.alias(pkg) + "."
			}
			q, err := p.requalify(args)
			if err != nil {
				return "", fmt.Errorf("%s: %w", name, err)
			}
			return qual + base + "[" + q + "]", nil
		}
		if pkg := t.PkgPath(); pkg != "" {
			if p.selfs[pkg] {
				if p.known != nil && !p.known[name] {
					// 同包里没进符号表的类型：未导出的补一个占位声明
					// （只用于类型检查，运行期用的是原生类型）。
					if name[0] >= 'a' && name[0] <= 'z' {
						if !p.forward[name] {
							p.forward[name] = true
							p.warnf("type %s is not in the table: declared as an opaque placeholder", name)
						}
						return name, nil
					}
					return "", fmt.Errorf("exported type %s is not in the table", name)
				}
				return name, nil
			}
			if n := yaegi2ReflectPkgName(t, name); n != "" {
				if p.pkgNames == nil {
					p.pkgNames = make(map[string]string)
				}
				p.pkgNames[pkg] = n
			}
			if p.available != nil && !p.available(pkg) {
				if !token.IsExported(name) {
					return "", fmt.Errorf("cannot name the unexported type %q", pkg+"."+name)
				}
				if p.missing != nil {
					p.missing.add(pkg, p.pkgNames[pkg], name, t)
				}
			}
			return p.alias(pkg) + "." + name, nil
		}
		return name, nil
	}
	return p.kindTyp(t)
}

// requalify 把 reflect 打印的类型文本里的完整 import path 换成包别名：
// "iter.Seq2[github.com/x/y.Result]" 的类型实参 -> "Result"（目标包自己）。
func (p *yaegi2TypePrinter) requalify(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		if !yaegi2RunChar(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && yaegi2RunChar(s[j]) {
			j++
		}
		run := s[i:j]
		i = j

		path, name, ok := yaegi2SplitQualified(run)
		if !ok {
			if strings.ContainsAny(run, "./") {
				return "", fmt.Errorf("cannot name the type %q", run)
			}
			b.WriteString(run) // int、string 之类
			continue
		}
		if name[0] < 'A' || name[0] > 'Z' {
			// 别的包的未导出类型：页面不能引用，声明桩也没法写
			return "", fmt.Errorf("cannot name the unexported type %q", run)
		}
		if p.selfs[path] {
			b.WriteString(name)
			continue
		}
		b.WriteString(p.alias(path) + "." + name)
	}
	return b.String(), nil
}

// yaegi2RunChar 报告 c 是否属于"路径或标识符"的一段。
func yaegi2RunChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '_', c == '/', c == '.', c == '-':
		return true
	}
	return false
}

// yaegi2SplitQualified 把 "gopkg.in/yaml.v3.Node" 拆成
// ("gopkg.in/yaml.v3", "Node")；拆不出来时 ok 为 false。
func yaegi2SplitQualified(s string) (path, name string, ok bool) {
	for i := len(s) - 1; i > 0; i-- {
		if s[i] != '.' {
			continue
		}
		pre, suf := s[:i], s[i+1:]
		if !token.IsIdentifier(suf) {
			continue
		}
		// 前缀要么含 '/'（真正的 import path），要么是纯小写包名（"time"）
		if !strings.ContainsRune(pre, '/') && pre != strings.ToLower(pre) {
			continue
		}
		return pre, suf, true
	}
	return "", "", false
}

// kindTyp 打印 t 的底层类型（不看 t 自己的名字，用于 "type X <底层>"）。
func (p *yaegi2TypePrinter) kindTyp(t reflect.Type) (string, error) {
	switch t.Kind() {
	case reflect.Bool:
		return "bool", nil
	case reflect.Int:
		return "int", nil
	case reflect.Int8:
		return "int8", nil
	case reflect.Int16:
		return "int16", nil
	case reflect.Int32:
		return "int32", nil
	case reflect.Int64:
		return "int64", nil
	case reflect.Uint:
		return "uint", nil
	case reflect.Uint8:
		return "uint8", nil
	case reflect.Uint16:
		return "uint16", nil
	case reflect.Uint32:
		return "uint32", nil
	case reflect.Uint64:
		return "uint64", nil
	case reflect.Uintptr:
		return "uintptr", nil
	case reflect.Float32:
		return "float32", nil
	case reflect.Float64:
		return "float64", nil
	case reflect.Complex64:
		return "complex64", nil
	case reflect.Complex128:
		return "complex128", nil
	case reflect.String:
		return "string", nil
	case reflect.UnsafePointer:
		return p.alias("unsafe") + ".Pointer", nil
	case reflect.Pointer:
		e, err := p.typ(t.Elem())
		if err != nil {
			return "", err
		}
		return "*" + e, nil
	case reflect.Slice:
		e, err := p.typ(t.Elem())
		if err != nil {
			return "", err
		}
		return "[]" + e, nil
	case reflect.Array:
		e, err := p.typ(t.Elem())
		if err != nil {
			return "", err
		}
		return "[" + strconv.Itoa(t.Len()) + "]" + e, nil
	case reflect.Map:
		k, err := p.typ(t.Key())
		if err != nil {
			return "", err
		}
		v, err := p.typ(t.Elem())
		if err != nil {
			return "", err
		}
		return "map[" + k + "]" + v, nil
	case reflect.Chan:
		e, err := p.typ(t.Elem())
		if err != nil {
			return "", err
		}
		switch t.ChanDir() {
		case reflect.RecvDir:
			return "<-chan " + e, nil
		case reflect.SendDir:
			return "chan<- " + e, nil
		}
		return "chan " + e, nil
	case reflect.Func:
		sig, err := p.sig(t, 0)
		if err != nil {
			return "", err
		}
		return "func" + sig, nil
	case reflect.Interface:
		if t.NumMethod() == 0 {
			return "any", nil
		}
		var b strings.Builder
		b.WriteString("interface {\n")
		for i := 0; i < t.NumMethod(); i++ {
			m := t.Method(i)
			// 接口方法的 Method.Type 不含接收者，Method.Func 是零值。
			sig, err := p.sig(m.Type, 0)
			if err != nil {
				return "", err
			}
			b.WriteString("\t" + m.Name + sig)
			b.WriteString("\n")
		}
		b.WriteString("}")
		return b.String(), nil
	case reflect.Struct:
		// 字段必须按原生顺序、原生名字、原生类型逐个列出：VM 取字段是按
		// 下标（vm/exec.go 的 OpField: s.Field(C)），顺序错了会读到别的字段。
		var b strings.Builder
		b.WriteString("struct {\n")
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			ft, err := p.typ(f.Type)
			if err != nil {
				if f.PkgPath == "" || f.Anonymous { // 导出字段或嵌入字段：必须能命名
					return "", fmt.Errorf("field %s: %w", f.Name, err)
				}
				// 未导出字段的类型不可命名：占位保住字段下标（页面也碰不到它）
				p.warnf("%s: field %s is declared as struct{} (%v)", t, f.Name, err)
				ft = "struct{}"
			}
			b.WriteString("\t")
			if !f.Anonymous {
				b.WriteString(f.Name + " ")
			}
			b.WriteString(ft)
			if f.Tag != "" {
				b.WriteString(" " + strconv.Quote(string(f.Tag)))
			}
			b.WriteString("\n")
		}
		b.WriteString("}")
		return b.String(), nil
	}
	return "", fmt.Errorf("unsupported type %s", t)
}

// typeDecl 打印 "type Name <底层>"；表里两个名字指向同一个具名类型时（别名）
// 打印 "type Name = <具名类型>"，否则页面里两个名字会被当成不同类型。
func (p *yaegi2TypePrinter) typeDecl(name string, t reflect.Type) (string, error) {
	if tn := t.Name(); tn != "" && tn != name {
		e, err := p.typ(t)
		if err != nil {
			return "", err
		}
		return "type " + name + " = " + e, nil
	}
	e, err := p.kindTyp(t)
	if err != nil {
		return "", err
	}
	return "type " + name + " " + e, nil
}

// varDecl 打印 "var Name T"。
func (p *yaegi2TypePrinter) varDecl(name string, t reflect.Type) (string, error) {
	e, err := p.typ(t)
	if err != nil {
		return "", err
	}
	return "var " + name + " " + e, nil
}

// methodDecls 打印类型 recv 的全部导出方法（值接收者 + 指针接收者），
// 返回声明源码与无法打印的说明。接口类型的方法在接口体里，不在这里。
func (p *yaegi2TypePrinter) methodDecls(recv string, t reflect.Type) ([]string, []string) {
	if t.Kind() == reflect.Interface {
		return nil, nil
	}
	var (
		out  []string
		warn []string
		seen = make(map[string]bool)
	)
	add := func(ptr bool, m reflect.Method) {
		seen[m.Name] = true
		d, err := p.methodDecl(recv, ptr, m)
		if err != nil {
			warn = append(warn, fmt.Sprintf("method %s.%s: %v", recv, m.Name, err))
			return
		}
		out = append(out, d)
	}
	for i := 0; i < t.NumMethod(); i++ {
		add(false, t.Method(i))
	}
	if t.Kind() != reflect.Pointer { // 具名指针类型不能再取指针方法集
		pt := reflect.PointerTo(t)
		for i := 0; i < pt.NumMethod(); i++ {
			if m := pt.Method(i); !seen[m.Name] {
				add(true, m)
			}
		}
	}
	return out, warn
}

// methodDecl 打印一个没有函数体的方法声明。
func (p *yaegi2TypePrinter) methodDecl(recv string, ptr bool, m reflect.Method) (string, error) {
	sig, err := p.sig(m.Type, 1) // 第 0 个参数是接收者
	if err != nil {
		return "", err
	}
	r := recv
	if ptr {
		r = "*" + recv
	}
	return "func (x " + r + ") " + m.Name + sig, nil
}

// sig 打印函数签名的参数与返回值部分（skip 为跳过的前置参数个数，用于方法）。
func (p *yaegi2TypePrinter) sig(t reflect.Type, skip int) (string, error) {
	var b strings.Builder
	b.WriteString("(")
	for i := skip; i < t.NumIn(); i++ {
		if i > skip {
			b.WriteString(", ")
		}
		if t.IsVariadic() && i == t.NumIn()-1 {
			e, err := p.typ(t.In(i).Elem())
			if err != nil {
				return "", err
			}
			b.WriteString("..." + e)
			continue
		}
		e, err := p.typ(t.In(i))
		if err != nil {
			return "", err
		}
		b.WriteString(e)
	}
	b.WriteString(")")

	switch t.NumOut() {
	case 0:
	case 1:
		e, err := p.typ(t.Out(0))
		if err != nil {
			return "", err
		}
		b.WriteString(" " + e)
	default:
		b.WriteString(" (")
		for i := 0; i < t.NumOut(); i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			e, err := p.typ(t.Out(i))
			if err != nil {
				return "", err
			}
			b.WriteString(e)
		}
		b.WriteString(")")
	}
	return b.String(), nil
}
