package vweb_dynamic

/*
安全模式的本地实现：替代 github.com/traefik/yaegi/v2/host。

不直接用 host 包的原因只有一个：host/host.go 为了"宿主忘不了 AOT 副本"这一件事
import 了 github.com/traefik/yaegi/v2/aot/all，于是整个标准库与若干第三方库的
AOT 副本被编进宿主（windows/amd64 实测约 +14MB），而本包真正用到 host 的只有
两样东西——一套安全默认值（host.Options）和一次配置检查（host.Check）。两者都
是 vm 公开 API 的薄封装，复制过来即可（yaegi v2 自己的 internal/noaottest 也是
这么做的），AOT 副本改由使用者按需链接：

	import _ "your/module/aot/github.com/foo/bar"

一个也不 import 时 AOT 模式自动关闭，标准库用真实实现（代价见 yaegi2.go 顶部的
注释与 Yaegi2.AOT）。
*/

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/traefik/yaegi/v2/shims"
	"github.com/traefik/yaegi/v2/vm"
)

// 安全模式的上限，取值与 yaegi v2 host 包一致（host.Budget 等）。
const (
	// yaegi2HostBudget 是一次调用的步数上限（解释执行的调用与向后跳转，
	// 一次 native 调用或 select 计更多），也是它令牌桶的容量。
	yaegi2HostBudget = 100_000_000
	// yaegi2HostBudgetRate 是令牌桶每秒回填的步数：平均用量低于它的调用
	// 可以一直跑（长连接、流式输出），`for {}` 仍会在约 0.3 秒内耗尽。
	yaegi2HostBudgetRate = 100_000_000
	// yaegi2HostBackgroundRate 是页面所有后台 goroutine 合起来的每秒步数。
	yaegi2HostBackgroundRate = 50_000_000
	// yaegi2HostMaxMemory 是页面占用内存的上限（1 GiB）。
	yaegi2HostMaxMemory = 1 << 30
	// yaegi2HostMaxStack 是单个 goroutine 的栈上限（256 MiB），超过以
	// vm.ErrStackOverflow 结束。
	yaegi2HostMaxStack = 256 << 20
	// yaegi2HostMaxGoroutines 是页面能同时拥有的 goroutine 数。
	yaegi2HostMaxGoroutines = 1000
	// yaegi2HostLoadTimeout 是一次载入（解析 + 类型检查 + 构建）的时间上限。
	yaegi2HostLoadTimeout = 30 * time.Second
)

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
//     （见 Yaegi2AOTCopies）。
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

// Yaegi2HostOptions 返回安全模式的基准选项：与 yaegi v2 的 host.Options()
// 逐字段相同，只是不 import host 包（因此不会把 aot/all 的 AOT 副本编进宿主），
// 并且不预设 AOT——AOT 由 Yaegi2.Host 与已注册的副本决定。
//
// 它给出：限制级 import（Unrestricted 关闭）、os/exec 变成返回错误
// （vm.ExecMock）、os.Exit 与 log.Fatal* 变成 panic（PanicOnFatal）、
// 空的页面环境变量副本、CPU（Budget/BudgetRate/BackgroundRate）、内存
// （MaxMemory）、goroutine（MaxGoroutines）、栈（MaxStack）、载入时间
// （LoadTimeout）上限，接受 yaegi 的宽松语法（未使用的变量/import、未使用的
// 表达式值、重复声明、yaegi:tags、测试文件、更新的 go 指令、归档导入、
// 不一致的 vendor），用 shims 替换读运行时内部实现的库，并且遇到"无法运行的
// 代码"在载入期就拒绝（RefuseAtCall）而不是在请求中间 panic。
//
// 需要收紧或放宽时，改返回值即可，改完要过 Yaegi2CheckOptions。
func Yaegi2HostOptions() vm.Options {
	return vm.Options{
		// 副本的 Go 版本对不上时退回默认模式，而不是让所有页面都载入失败
		// （vm.aotGate；Notes 会说明原因）。
		StaleAOTFallback:            true,
		Budget:                      yaegi2HostBudget,
		BudgetRate:                  yaegi2HostBudgetRate,
		BackgroundRate:              yaegi2HostBackgroundRate,
		PanicOnFatal:                true,
		QuietBudget:                 true,
		MaxMemory:                   yaegi2HostMaxMemory,
		MaxStack:                    yaegi2HostMaxStack,
		MaxGoroutines:               yaegi2HostMaxGoroutines,
		LoadTimeout:                 yaegi2HostLoadTimeout,
		Env:                         []string{}, // 一个变量也不给（nil 会是宿主全部环境变量）
		IgnoreSoftErrors:            true,
		IgnoreUnusedExprs:           true,
		IgnoreTestFiles:             true,
		IgnoreDuplicateDecls:        true,
		YaegiTags:                   true,
		AllowNewerGo:                true,
		ImportFromArchive:           true,
		IgnoreInconsistentVendoring: true,
		StubAssembly:                true,
		RefuseAtCall:                true,
		Exec:                        vm.ExecMock,
		Shims:                       shims.All(),
	}
}

// Yaegi2CheckError 是 Yaegi2CheckOptions 的错误：选项不适合运行不受信任的页面。
// Problems 里每个被拒绝的选项一条 *Yaegi2OptionError，errors.As 能找到它们
// （Unwrap）。它不是 *vm.LoadError：错的是宿主的配置，不是页面，所以调用方
// 不该在它上面换引擎重试。
type Yaegi2CheckError struct {
	Problems []*Yaegi2OptionError
}

func (e *Yaegi2CheckError) Error() string {
	msgs := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		msgs[i] = p.Error()
	}
	return "yaegi2: options not safe for untrusted pages: " + strings.Join(msgs, "\n")
}

// Unwrap 返回各个问题，供 errors.Is / errors.As 使用。
func (e *Yaegi2CheckError) Unwrap() []error {
	out := make([]error, len(e.Problems))
	for i, p := range e.Problems {
		out[i] = p
	}
	return out
}

// Yaegi2OptionError 是一个被拒绝的选项。
type Yaegi2OptionError struct {
	// Option 是 vm.Options 的字段名："Budget"、"Sandbox.Budget"、
	// `Modes["fmt"]`……
	Option string
	// Reason 说明原因，带选项名。
	Reason string
	// Err 是底层原因，可能为 nil。
	Err error
}

func (e *Yaegi2OptionError) Error() string { return e.Reason }

// Unwrap 返回底层原因。
func (e *Yaegi2OptionError) Unwrap() error { return e.Err }

// Yaegi2CheckOptions 在 o 不适合运行不受信任的页面时返回 *Yaegi2CheckError，
// 否则返回 nil。它拒绝：
//   - Unrestricted、RealProcess、Exec == vm.ExecReal：它们把宿主进程交给页面；
//   - 0 或负的上限（Budget、BackgroundRate、MaxGoroutines、MaxMemory、
//     LoadTimeout）、负的 MaxStack、LoadLimits 里 0 或负的字段：vm 会把它们
//     当成"不限制"；
//   - 0 或负的 BudgetRate：Budget 于是变成每次调用的总量，长输出会在中途死掉；
//   - Budget 或 MaxGoroutines 为 0 或负的 Sandbox（Sandbox 会顶掉这两个值）；
//   - GoList 与 Src：go list 会在页面上跑 Go 工具链，既没有 LoadLimits 也没有
//     载入炸弹检查；
//   - AOT 打开时对"有 AOT 副本的包"指定 ModeNative：native 包看不到页面类型的
//     方法，与 AOT 的语义冲突（flag 例外：受限页面在 AOT 模式下也用 native 的
//     flag，见 vm.stdAOTModes）；
//   - AllowStaleAOT：副本会缺宿主 Go 补丁版本的修复；
//   - NoPreflight：无法运行的代码会在请求中间 panic，而不是载入期失败；
//   - nil 的 Env（等于把宿主的全部环境变量给页面）与关闭的 PanicOnFatal。
//
// 与 yaegi v2 的 host.Check 的唯一差别：它不要求宿主注册了 AOT 副本
// （host 的要求来自它自己 import 的 aot/all）。本包的设计是"副本按需注册"，
// 没有副本时 AOT 自动退化为 native，因此不把"没有副本"当成配置错误。
func Yaegi2CheckOptions(o vm.Options) error {
	var problems []*Yaegi2OptionError
	bad := func(option, reason string) {
		problems = append(problems, &Yaegi2OptionError{Option: option, Reason: reason})
	}

	if o.Unrestricted {
		bad("Unrestricted", "Unrestricted is on: the page is not restricted")
	}
	if o.RealProcess {
		bad("RealProcess", "RealProcess is on: the page can end the host and run programs")
	}
	if o.Exec == vm.ExecReal {
		bad("Exec", "Exec is ExecReal: the page can run programs")
	}

	// 上限为零或负 = vm 眼里"不限制"。
	type limit struct {
		name string
		off  bool
	}
	limits := []limit{
		{"Budget", o.Budget <= 0},
		{"BackgroundRate", o.BackgroundRate <= 0},
		{"MaxGoroutines", o.MaxGoroutines <= 0},
		{"MaxMemory", o.MaxMemory <= 0},
		{"LoadTimeout", o.LoadTimeout <= 0},
	}
	if l := o.LoadLimits; l != nil {
		limits = append(limits,
			limit{"LoadLimits.MaxTotalSourceBytes", l.MaxTotalSourceBytes <= 0},
			limit{"LoadLimits.MaxFiles", l.MaxFiles <= 0},
			limit{"LoadLimits.MaxPackages", l.MaxPackages <= 0})
	}
	if sb := o.Sandbox; sb != nil {
		limits = append(limits,
			limit{"Sandbox.Budget", sb.Budget <= 0},
			limit{"Sandbox.MaxGoroutines", sb.MaxGoroutines <= 0})
	}
	for _, l := range limits {
		if l.off {
			bad(l.name, l.name+" is 0 or negative: no limit")
		}
	}

	if o.BudgetRate <= 0 {
		bad("BudgetRate", "BudgetRate is 0 or negative: Budget is a total per call, so a long response through the page (a stream) dies")
	}
	if o.MaxStack < 0 {
		bad("MaxStack", "MaxStack is negative: no bound on the stack of a goroutine")
	}
	if o.GoList {
		bad("GoList", "GoList is on: go list runs the Go toolchain on the page, without LoadLimits nor the checks of the load bombs")
	}
	if len(o.Src) > 0 {
		bad("Src", "Src is set: it loads with go list (GoList), without LoadLimits nor the checks of the load bombs")
	}
	if o.AllowStaleAOT {
		bad("AllowStaleAOT", "AllowStaleAOT is on: the AOT copies can miss the security fixes of the Go version of the host")
	}
	if o.NoPreflight {
		bad("NoPreflight", "NoPreflight is on: code the VM cannot run panics in the middle of a request instead of failing the load")
	}
	if o.AOT {
		for _, p := range slices.Sorted(maps.Keys(o.Modes)) {
			// 没有显式模式时，ModeFor 只给"注册了副本"的包 ModeAOT。
			if o.Modes[p] == vm.ModeNative && p != "flag" && vm.ModeFor(nil, true, p) == vm.ModeAOT {
				bad(fmt.Sprintf("Modes[%q]", p), fmt.Sprintf("Modes[%q] is ModeNative, but %s has an AOT copy: the native package sees a value of the page without its methods, as in VM mode", p, p))
			}
		}
	}
	if o.Env == nil {
		bad("Env", "Env is nil: the page gets a copy of the whole host environment")
	}
	if !o.PanicOnFatal {
		bad("PanicOnFatal", "PanicOnFatal is off: a page that unlocks an unlocked mutex ends the host")
	}

	if len(problems) == 0 {
		return nil
	}
	return &Yaegi2CheckError{Problems: problems}
}

// yaegi2SetEnv 设置页面的环境变量：opts.Env，以及有 Sandbox 时的
// opts.Sandbox.Env（Sandbox 会忽略 opts.Env）。nil 在这里是"空环境"，
// 不是宿主环境——要宿主环境用 Yaegi2HostEnv。
func yaegi2SetEnv(opts *vm.Options, env []string) {
	if env == nil {
		env = []string{}
	}
	opts.Env = env
	if opts.Sandbox != nil {
		opts.Sandbox.Env = env
	}
}

// Yaegi2HostEnv 返回宿主进程环境变量的副本，用作 Yaegi2Host.Env：页面看到
// 与宿主相同的变量（v1 的行为）。副本在调用时取，之后宿主再改环境变量，
// 页面看不到。
func Yaegi2HostEnv() []string {
	return os.Environ()
}

// Yaegi2EnvFilter 返回宿主环境里名字在 names 中、或以 prefixes 中某一项为前缀的
// 变量（"key=value" 形式），用作 Yaegi2Host.Env：只把页面需要的变量（和秘密）
// 给它。空的前缀被忽略（不能因为配置里多了一个空项就把宿主的全部秘密给页面）。
// 返回值永不为 nil：nil 的 Env 是"宿主全部环境变量"，空切片才是"一个也不给"。
func Yaegi2EnvFilter(names, prefixes []string) []string {
	out := []string{}
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if slices.Contains(names, k) {
			out = append(out, kv)
			continue
		}
		for _, p := range prefixes {
			if p != "" && strings.HasPrefix(k, p) {
				out = append(out, kv)
				break
			}
		}
	}
	return out
}

// Yaegi2AOTCopies 返回已经注册进宿主的 AOT 副本的 import path（升序）。
//
// 副本由 cmd/aotgen 生成，注册发生在生成包的 init（vm.RegisterAOT），所以这个
// 列表就是"宿主 import 了哪些副本包"。本包自己不 import 任何副本：为空时
// AOT 模式自动关闭，标准库走真实实现。
func Yaegi2AOTCopies() []string {
	return vm.AOTPackages()
}

// Yaegi2AOTGoVersions 返回已注册副本是用哪些 Go 版本生成的（升序，空字符串
// 表示该副本没有记录版本，例如第三方库的副本）。宿主可以用它与
// runtime.Version() 一起记日志：标准库副本只带生成时那个补丁版本的修复。
func Yaegi2AOTGoVersions() []string {
	return vm.AOTGoVersions()
}

// AOTFallback 返回最近一次 Parse 载入时"AOT 副本被放弃、改为解释执行"的包与
// 原因（vm.Machine.AOTFallback）：页面带的那个库与副本的 module/版本/源码哈希
// 不一致（GOPATH 模式下没有模块版本，第三方库一律落在这里），或者副本被显式
// 设成了 vm.ModeInterp。
//
// 没打开 AOT、没有注册副本、还没 Parse 时返回 nil。它是"按需 AOT"的观测点：
// 想确认某个包这次到底跑的是副本还是解释执行，看这里（真的跑了副本的包不在
// 这个表里，在 Yaegi2AOTCopies 里）。
func (T *Yaegi2) AOTFallback() map[string]string {
	rt := T.cur.Load()
	if rt == nil || rt.plugin == nil || rt.plugin.M == nil || len(rt.plugin.M.AOTFallback) == 0 {
		return nil
	}
	out := make(map[string]string, len(rt.plugin.M.AOTFallback))
	maps.Copy(out, rt.plugin.M.AOTFallback)
	return out
}
