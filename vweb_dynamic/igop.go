package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/456vv/vweb/v3"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib"
	"github.com/goplus/ixgo"
	_ "github.com/goplus/ixgo/pkg" // 加入默认包
	"golang.org/x/tools/go/ssa"
)

// 单个页面（同一快照）默认并发执行的 Interp 数量上下限。
// 见 Ixgo.MaxConcurrency 与 interpPool 中的 icall 槽位说明。
const (
	minIxgoConcurrency = 2
	maxIxgoConcurrency = 16
)

var ixgoOnce sync.Once

// ixgoRuntime 是 parse 成功后发布的不可变运行快照：
// 入口函数名与并发执行用的 Interp 池。
//
// 为什么需要 Interp 池（而不是直接在 ctx 上 RunFunc）：
//   - ixgo 的解释执行状态全部在 ixgo.Interp 上（frame 栈、全局变量表、defer 表、
//     惰性类型/方法表等），ixgo.Context 只承担编译产物与元数据；
//   - ixgo.Context.RunFunc 每次调用都新建一个 Interp，而在未开启
//     ixgo.SupportMultipleInterp 时，新建 Interp 会执行进程级的
//     reflectx.ResetAll() / reflectx.Default.Reset()，既不是并发安全的，
//     也会把同进程内其它 Interp 的方法表（icall 桩）全部作废；
//   - 因此本包统一使用 ixgo.SupportMultipleInterp 模式，自己池化并复用 Interp：
//     同一时刻一个 Interp 只借给一个 Execute，天然并发安全，
//     同时避开每次执行都重建 Interp 的固定开销。
//     实测（i7-4700MQ）：复用 Interp 约 15µs/次，每次新建约 940µs/次，相差约 60 倍。
type ixgoRuntime struct {
	entryName string
	pool      *interpPool
}

// run 借用池中的一个 Interp 执行入口函数，执行完成后归还。
// 用 defer 归还，保证 RunFunc panic 时 Interp 不会永远丢失（否则池会被耗尽）。
func (rt *ixgoRuntime) run(entryName string, in ...any) (retn any, err error) {
	interp, err := rt.pool.get()
	if err != nil {
		return nil, err
	}
	defer rt.pool.put(interp)
	return interp.RunFunc(entryName, in...)
}

// close 关闭快照：释放空闲 Interp，仍在执行中的 Interp 在归还时释放。
func (rt *ixgoRuntime) close() {
	rt.pool.close()
}

// interpPool 是一个快照上 *ixgo.Interp 的池。
//
// 借用规则：一个 Interp 同一时刻只能被一个 goroutine 使用（其全局变量表、
// 惰性类型表、defer 表都是无锁可变状态），因此池是"独占借用 + 归还"。
//
// 容量与 ixgo 的 icall 槽位有关：每个 Interp 在创建时会在进程级的
// reflectx 方法桩表（abi.Default，默认容量 2560）中占用若干槽位，
// 槽位耗尽后 ixgo 会分配失败并在 TypesRecord.setMethods 中 log.Fatalf（进程退出）。
// 所以池上限必须远小于 槽位总数/单 Interp 槽位数，且不宜大于 CPU 数太多。
type interpPool struct {
	ctx   *ixgo.Context
	pkg   *ssa.Package
	limit int32

	created atomic.Int32 // 已创建的（池内）Interp 数量
	free    chan *ixgo.Interp
	done    chan struct{} // 关闭信号

	mu     sync.Mutex // 保护 closed 与 free 的写入，避免关闭瞬间漏放槽位
	closed bool
}

func newInterpPool(ctx *ixgo.Context, pkg *ssa.Package, limit int) *interpPool {
	if limit < 1 {
		limit = 1
	}
	return &interpPool{
		ctx:   ctx,
		pkg:   pkg,
		limit: int32(limit),
		free:  make(chan *ixgo.Interp, limit),
		done:  make(chan struct{}),
	}
}

// get 借出一个 Interp：优先复用空闲的，其次在未达上限时新建，最后等待其它 goroutine 归还。
func (p *interpPool) get() (*ixgo.Interp, error) {
	select {
	case interp := <-p.free:
		return interp, nil
	default:
	}

	if p.created.Add(1) <= p.limit {
		interp, err := p.ctx.NewInterp(p.pkg)
		if err != nil {
			p.created.Add(-1)
			return nil, err
		}
		return interp, nil
	}
	p.created.Add(-1)

	// 已达上限：等待归还（天然限流）。快照被替换/关闭时不再等待，
	// 退化为一次性 Interp，用完后在 put 中立即释放。
	select {
	case interp := <-p.free:
		return interp, nil
	case <-p.done:
		return p.ctx.NewInterp(p.pkg)
	}
}

// put 归还 Interp；池已关闭时直接释放，避免 icall 槽位泄漏。
func (p *interpPool) put(interp *ixgo.Interp) {
	if interp == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		p.release(interp)
		return
	}
	select {
	case p.free <- interp:
	default:
		// 理论上不会发生（free 容量 == limit 且创建数受限），兜底释放。
		p.mu.Unlock()
		p.release(interp)
		return
	}
	p.mu.Unlock()
}

// release 释放一个 Interp 占用的 reflectx icall 槽位。
// SupportMultipleInterp 模式下必须显式调用，否则槽位永久泄漏。
func (p *interpPool) release(interp *ixgo.Interp) {
	interp.UnsafeRelease()
}

// close 关闭池：唤醒等待者，并释放目前空闲的 Interp。
// 仍在执行中的 Interp 会在 put 时被释放。
func (p *interpPool) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()

	close(p.done)
	for {
		select {
		case interp := <-p.free:
			p.release(interp)
		default:
			return
		}
	}
}

// Ixgo 动态页面执行引擎（基于 ixgo 解释器）。
//
// 并发安全说明：
//   - SetPath 与 Execute 可并发；Execute 使用快照，不受路径切换影响。
//   - Parse / ParseFile / ParseText 成功后原子发布新快照；失败保留旧快照，
//     已开始的 Execute 继续持有旧快照直到完成，不受影响。
//   - Close 清空快照；已在执行的 Execute 继续持有旧快照直到完成。
//   - 同一快照上的多个 Execute 各自借用一个独立的 ixgo.Interp 并行执行，
//     只在 Interp 数量达到上限（MaxConcurrency）时才排队等待。
//
// 需要后台任务时，请在入口函数返回前 join（channel / WaitGroup）。
type Ixgo struct {
	rootPath string // 文件根目录
	pagePath string // 当前页面文件路径

	// MaxConcurrency 限制单个已解析页面同时执行的入口函数数量
	// （即每个快照的 ixgo.Interp 池上限）。<=0 时默认取 GOMAXPROCS
	// 并限制在 2..16 之间。设置过大有耗尽 ixgo icall 槽位的风险，
	// 详见 interpPool 的说明。
	MaxConcurrency int

	mu  sync.RWMutex                // 保护 rootPath / pagePath / MaxConcurrency
	cur atomic.Pointer[ixgoRuntime] // 原子发布当前运行快照；nil 表示未解析/已关闭
}

// init 注册内置函数到 ixgo（只执行一次）
func (T *Ixgo) init() {
	ixgoOnce.Do(func() {
		// 增加内置函数
		for name, fn := range TemplateFunc {
			ixgo.RegisterExternal(name, fn)
		}
	})
}

// SetPath 设置根目录与页面路径
func (T *Ixgo) SetPath(root, page string) {
	T.mu.Lock()
	defer T.mu.Unlock()

	T.rootPath = filepath.Clean(root)
	T.pagePath = filepath.Clean(page)
}

// concurrencyLimit 返回当前配置下每个快照允许的并发执行数。
func (T *Ixgo) concurrencyLimit() int {
	T.mu.RLock()
	n := T.MaxConcurrency
	T.mu.RUnlock()

	if n > 0 {
		return n
	}
	n = runtime.GOMAXPROCS(0)
	if n < minIxgoConcurrency {
		n = minIxgoConcurrency
	}
	if n > maxIxgoConcurrency {
		n = maxIxgoConcurrency
	}
	return n
}

// setHeaderLine 解析缓冲区头部的模板头注释
func (T *Ixgo) setHeaderLine(buf *bytes.Buffer) templateHeader {
	l := fileHeaderLine(buf)
	return parseTemplateHeader(l)
}

// ParseText 从字符串解析动态页面
func (T *Ixgo) ParseText(name, content string) error {
	buf := bytes.NewBufferString(content)
	return T.parse(name, buf)
}

// ParseFile 从文件解析动态页面
func (T *Ixgo) ParseFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return T.Parse(file)
}

// Parse 从 Reader 解析动态页面
func (T *Ixgo) Parse(r io.Reader) (err error) {
	buf := bytes.NewBuffer(nil)
	if _, err = buf.ReadFrom(r); err != nil {
		return err
	}
	return T.parse("main.go", buf)
}

// parse 核心解析逻辑。
// 解析成功后通过 cur.Swap 原子发布新快照并释放旧快照的空闲 Interp；
// 失败时不修改 cur（保留旧快照）。
func (T *Ixgo) parse(filename string, buf *bytes.Buffer) error {
	T.init()

	// 读取 rootPath/pagePath 快照，parse 全程使用局部变量；
	// 与 SetPath 并发时不需持有 Ixgo.mu，也不再串行化整个解析过程。
	T.mu.RLock()
	root := T.rootPath
	page := T.pagePath
	T.mu.RUnlock()

	// SupportMultipleInterp：允许同进程内多个 Interp 并存，
	// 新建 Interp 时不再执行进程级 reflectx.ResetAll()。
	iCtx := ixgo.NewContext(ixgo.EnableNoStrict | ixgo.SupportMultipleInterp)
	// Lookup 闭包捕获 parse 时的 root 快照，避免 SetPath 后续切换导致旧 ctx 加载新路径。
	iCtx.Lookup = func(_, p string) (dir string, found bool) {
		return T.lookup(root, p)
	}

	// setHeaderLine 会消费掉文件头的 // 注释行，解析出来的行号因此比用户看到的少。
	// 记下被吃掉的换行数，检查 go 语句时补回去，保证报出来的行号能对上文件。
	src := buf.String()
	th := T.setHeaderLine(buf)
	entryName := th.EntryName
	headLines := strings.Count(src[:len(src)-buf.Len()], "\n")

	apkg := &ast.Package{
		Name:  "main",
		Files: map[string]*ast.File{},
	}

	dir := filepath.Dir(page)
	for _, f := range th.File {
		var p string
		if path.IsAbs(f) {
			p = filepath.Join(root, f)
		} else {
			p = filepath.Join(root, dir, f)
		}
		p = filepath.Clean(p)

		file, err := iCtx.ParseFile(p, nil)
		if err != nil {
			return fmt.Errorf("parse extend file %q: %w", p, err)
		}
		if err := checkPageGoroutine(th.GoroutineAllow, iCtx.FileSet, file, 0); err != nil {
			return err
		}
		apkg.Files[f] = file
	}

	// 加载main文件
	file, err := iCtx.ParseFile(filename, buf.String())
	if err != nil {
		return fmt.Errorf("parse main file %q: %w", filename, err)
	}
	if err := checkPageGoroutine(th.GoroutineAllow, iCtx.FileSet, file, headLines); err != nil {
		return err
	}
	apkg.Files[filename] = file

	sPkg, err := iCtx.LoadAstPackage(apkg.Name, apkg)
	if err != nil {
		return fmt.Errorf("load ast package: %w", err)
	}

	rt := &ixgoRuntime{
		entryName: entryName,
		pool:      newInterpPool(iCtx, sPkg, T.concurrencyLimit()),
	}
	if old := T.cur.Swap(rt); old != nil {
		// 旧快照的 Interp 不再被新请求使用；仍在执行中的会在归还时释放。
		old.close()
	}
	return nil
}

// checkPageGoroutine 按策略处理一个页面文件里的 go 语句。
//
// lineOffset 是"解析用的源码"与"用户看到的文件"之间的行差：main 文件在解析前
// 被 setHeaderLine 吃掉了若干行 // 注释，需要补回去；// file= 引入的文件从磁盘
// 原样解析，传 0。
//
// 只扫描页面自身的文件（main 与文件头 // file= 引入的文件），不扫描 import 的包：
// 后者的源码由 ixgo 的 importer 读取，本包拿不到 AST。
//
// 这里刻意"宁可错杀"：形如 go func(){...}() + <-done 的写法其实是安全的，
func checkPageGoroutine(pol string, fset *token.FileSet, file *ast.File, lineOffset int) error {
	// goroutineAllow 完全放行，不做任何检查。
	// 只应在页面确实于入口函数返回前 join 了所有 goroutine（channel / WaitGroup）
	// 时使用；否则逃逸的 goroutine 会按 Ixgo 文档里列出的方式串数据、串方法，
	// 甚至终止宿主进程。
	if pol == "true" {
		return nil
	}
	pos, found := findGoStmt(fset, file, lineOffset)
	if !found {
		return nil
	}

	// 未知取值：fail closed。
	return fmt.Errorf("%s（go 语句起的 goroutine 会活过 Execute，Interp 归还后会被别的请求复用；确认页面在入口函数返回前 join 了所有 goroutine 时，可在文件头设 // goroutineAllow=true）", pos.String())
}

// findGoStmt 返回文件里第一个 go 语句的位置（行号已按 lineOffset 校正）。
func findGoStmt(fset *token.FileSet, file *ast.File, lineOffset int) (token.Position, bool) {
	var pos token.Position
	ast.Inspect(file, func(n ast.Node) bool {
		if pos.IsValid() {
			return false
		}
		if gs, ok := n.(*ast.GoStmt); ok {
			pos = fset.Position(gs.Pos())
			return false
		}
		return true
	})
	if !pos.IsValid() {
		return token.Position{}, false
	}
	pos.Line += lineOffset
	return pos, true
}

// lookup 查找外部模块目录。
// root 由 parse 闭包传入（解析时快照），不读取 T.rootPath，因此并发安全。
func (T *Ixgo) lookup(root, path string) (dir string, found bool) {
	if root == "" {
		return "", false
	}
	dir = filepath.Join(root, "src", filepath.FromSlash(path))
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		found = true
	}
	return
}

// Execute 执行入口函数并将结果写入 out。
// 入口处加载一次 cur 快照并全程持有；Parse/Close 并发切换不影响本次调用。
func (T *Ixgo) Execute(entryName string, out io.Writer, in ...any) (err error) {
	var ctx context.Context
	if len(in) > 0 {
		if dot, ok := in[0].(vweb.DotContexter); ok {
			ctx = dot.Context()
		}
	}
	return T.ExecuteContext(ctx, entryName, out, in...)
}

func (T *Ixgo) ExecuteContext(ctx context.Context, entryName string, out io.Writer, in ...any) (err error) {
	if out == nil {
		return errors.New("out writer is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}

	T.init()

	rt := T.cur.Load()
	if rt == nil {
		return errTemplateNotParse
	}

	entryName = entryname(rt.entryName, entryName)

	// 借用独立 Interp 执行：同一快照上的多个 Execute 可并行，不再需要全局执行锁。
	retn, err := rt.run(entryName, in...)
	if err != nil {
		return err
	}

	switch rv := retn.(type) {
	case string:
		_, err = io.WriteString(out, rv)
	case []byte:
		_, err = out.Write(rv)
	case io.Reader:
		_, err = io.Copy(out, rv)
	case fmt.Stringer:
		_, err = io.WriteString(out, rv.String())
	case nil:
		// 无返回值，正常
	default:
		// 暂时不显示无法识别类型
		log.Printf("ixgo call %s returned unrecognized data type(%s)\n", entryName, reflect.TypeOf(rv).String())
		return fmt.Errorf("ixgo call %s returned unrecognized data type: %T", entryName, rv)
	}
	return err
}

// Close 释放资源：清空快照并释放空闲 Interp 占用的 icall 槽位。
// 已在执行的 Execute 继续持有旧快照直到完成，其 Interp 在归还时释放。
func (T *Ixgo) Close() error {
	if old := T.cur.Swap(nil); old != nil {
		old.close()
	}
	return nil
}
