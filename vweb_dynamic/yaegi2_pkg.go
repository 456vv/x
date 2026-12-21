package vweb_dynamic

// 页面包在 <GoPath>/src 下的装配与落盘（流水线的第 1~3 段）。
//
//	标头(fileHeaderLine/parseTemplateHeader)
//	  → 源文件(yaegi2Files: 主文件 + file= 引用的文件)
//	  → 改写(yaegi2File.rewrite: 包名、import "this")
//	  → 入口导出包装(yaegi2EntryWrappers)
//	  → this 包(yaegi2GenThis: 只有声明、没有函数体)
//	  → 落盘(yaegi2WriteDir: 只写变化过的文件)
//
// 为什么要改写：vm.Plugin.Call 只能调导出函数，而页面入口常常是小写的
// （entryName=lower）；页面包名也要从 main 改成 page（main 不能被 import）。
// 改写只替换"包名"与 import "this" 的字符串字面量，其余源码原样保留，所以
// vm 的类型错误里仍是用户写的文件名与行号。

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"hash/fnv"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/traefik/yaegi/v2/vm"
)

var (
	// yaegi2Once 保证 this 包源码与原生函数表只生成一次（进程内）。
	yaegi2Once      sync.Once
	yaegi2ThisSrc   string            // 生成的 this 包源码
	yaegi2ThisErr   error             // 生成失败的原因
	yaegi2ThisFiles map[string][]byte // 待写入的 this 包文件

	yaegi2Locks    sync.Map // 页面包目录 -> *sync.Mutex
	yaegi2ThisLock sync.Mutex
)

// ---- 路径与落盘 ----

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
	pkgPath = yaegi2CacheDir + "/" + yaegi2PagesDir + "/" + yaegi2PageName(page)
	dir = filepath.Join(goPath, "src", filepath.FromSlash(pkgPath))
	return dir, pkgPath
}

// yaegi2PageName 由页面路径生成稳定、合法的目录名：
// 可读前缀（小写字母数字下划线）+ 路径哈希，避免不同页面相互覆盖。
func yaegi2PageName(page string) string {
	name := filepath.ToSlash(filepath.Clean(page))

	h := fnv.New32a()
	h.Write([]byte(name)) // fnv 不会返回错误

	var b strings.Builder
	b.Grow(len(name) + 9)
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteByte(byte(r) + 'a' - 'A') // 统一小写，避免大小写不敏感文件系统冲突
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

// yaegi2WriteDir 把文件写入目录：先删除目录里本次不再生成的 .go 文件，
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
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		if _, ok := files[name]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	for name, src := range files {
		p := filepath.Join(dir, name)
		if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, src) {
			continue
		}
		if err := os.WriteFile(p, src, 0o666); err != nil {
			return err
		}
	}
	return nil
}

// yaegi2WriteThis 把 this 包写到 <GoPath>/src 下（内容不变时不重写）。
// 该包被所有页面共享，用单独的锁串行化写入。
func yaegi2WriteThis(goPath string) error {
	dir := filepath.Join(goPath, "src", filepath.FromSlash(yaegi2ThisPath))

	yaegi2ThisLock.Lock()
	defer yaegi2ThisLock.Unlock()
	return yaegi2WriteDir(dir, yaegi2ThisFiles)
}

// ---- 页面包源码 ----

// yaegi2Files 组装页面包的全部源文件（文件名 -> 内容），
// 同时返回入口函数映射（页面函数名 -> 可调用函数名）。
func yaegi2Files(root, page string, pageSrc []byte, th templateHeader) (map[string][]byte, map[string]string, error) {
	srcs := make([]*yaegi2File, 0, len(th.File)+1)

	// 主页面文件：沿用页面文件名，让 vm 的类型错误指向用户能识别的文件名
	f, err := yaegi2Parse(yaegi2GoFileName(page), pageSrc)
	if err != nil {
		return nil, nil, err
	}
	srcs = append(srcs, f)

	// 标头 file= 引用的额外文件（路径解析规则与 v1 一致）
	pageDir := filepath.Dir(page)
	for i, name := range th.File {
		p := filepath.Join(root, pageDir, name)
		if path.IsAbs(name) {
			p = filepath.Join(root, name)
		}
		contact, err := os.ReadFile(filepath.Clean(p))
		if err != nil {
			return nil, nil, err
		}
		f, err := yaegi2Parse(fmt.Sprintf("extra_%02d_%s", i, yaegi2GoFileName(p)), contact)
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

// text 返回 [from, to) 的源码文本
func (f *yaegi2File) text(from, to token.Pos) (string, error) {
	i, j := f.offset(from), f.offset(to)
	if i < 0 || j < i || j > len(f.src) {
		return "", fmt.Errorf("yaegi2: %s: invalid source range", f.name)
	}
	return string(f.src[i:j]), nil
}

// yaegi2Repl 是一处源码替换（[from, to) -> text）。
type yaegi2Repl struct {
	from, to int
	text     string
}

// rewrite 统一包名，并把 import "this" 指向生成的模板函数包。
func (f *yaegi2File) rewrite() ([]byte, error) {
	reps := make([]yaegi2Repl, 0, 1+len(f.file.Imports))

	// 包名不是 page 就改为 page。不用 main，因为 main 包不能被 import。
	if name := f.file.Name; name != nil && name.Name != yaegi2PagePkg {
		reps = append(reps, yaegi2Repl{f.offset(name.Pos()), f.offset(name.End()), yaegi2PagePkg})
	}
	for _, spec := range f.file.Imports {
		if !strings.Contains(spec.Path.Value, yaegi2ThisImport) {
			continue
		}
		if p, err := strconv.Unquote(spec.Path.Value); err == nil && p == yaegi2ThisImport {
			reps = append(reps, yaegi2Repl{f.offset(spec.Path.Pos()), f.offset(spec.Path.End()), strconv.Quote(yaegi2ThisPath)})
		}
	}
	if len(reps) == 0 {
		return f.src, nil
	}

	// 包名声明在 import 之前，替换区间天然有序，不需要排序。
	out := make([]byte, 0, len(f.src)+len(reps))
	last := 0
	for _, r := range reps {
		if r.from < last || r.to < r.from || r.to > len(f.src) {
			return nil, fmt.Errorf("yaegi2: %s: cannot rewrite source", f.name)
		}
		out = append(out, f.src[last:r.from]...)
		out = append(out, r.text...)
		last = r.to
	}
	return append(out, f.src[last:]...), nil
}

// yaegi2EntryWrappers 为页面里的非导出顶层函数生成导出包装，
// 返回包装源码（无包装时为空）与 页面函数名 -> 可调用函数名 的映射。
func yaegi2EntryWrappers(srcs []*yaegi2File) (string, map[string]string, error) {
	declared := yaegi2DeclaredNames(srcs) // 包装名不能与已有声明冲突

	var (
		body    strings.Builder
		entries = make(map[string]string)
	)
	for _, f := range srcs {
		for _, d := range f.file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			// init 不能作为值引用；泛型函数无法被 vm.Plugin.Call 实例化。
			if !ok || fn.Recv != nil || fn.Type.TypeParams != nil {
				continue
			}
			name := fn.Name.Name
			if name == "_" || name == "init" {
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

// yaegi2DeclaredNames 收集页面包的包级声明名。
func yaegi2DeclaredNames(srcs []*yaegi2File) map[string]bool {
	declared := make(map[string]bool)
	for _, f := range srcs {
		for _, d := range f.file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil { // 方法不算包级名字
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
	return declared
}

// wrapper 生成 fn 的导出包装函数源码（签名与 fn 一致）。
func (f *yaegi2File) wrapper(fn *ast.FuncDecl, name string) (string, error) {
	var (
		parts []string
		args  []string
		anon  int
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
				if nm == "_" { // 空白标识符不能转发，换个名字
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

	var results string
	if res := fn.Type.Results; res != nil && len(res.List) > 0 {
		from, to := res.Pos(), res.End()
		if res.Opening.IsValid() {
			from, to = res.Opening, res.Closing+1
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

// ---- this 包（模板函数） ----

// yaegi2InitThis 生成 this 包源码，并把模板函数注册成原生包（进程内一次）。
//
// Yaegi v2 的类型检查器需要真实的声明，因此 yaegi2GenThis 把每个函数的签名
// 打印成没有函数体的 Go 声明（等价于汇编实现），运行期由
// vm.RegisterNativePackage 注册的原生函数表提供实现。
func yaegi2InitThis() {
	yaegi2ThisSrc, yaegi2ThisErr = yaegi2GenThis(TemplateFunc)
	if yaegi2ThisErr != nil {
		return
	}
	yaegi2ThisFiles = map[string][]byte{yaegi2ThisImport + ".go": []byte(yaegi2ThisSrc)}

	funcs := make(map[string]reflect.Value, len(TemplateFunc))
	for name, fn := range TemplateFunc {
		funcs[name] = reflect.ValueOf(fn)
	}
	vm.RegisterNativePackage(&vm.Package{
		Path:  yaegi2ThisPath,
		Funcs: funcs,
	})
}

// yaegi2GenThis 由模板函数集生成 "this" 包源码。
func yaegi2GenThis(funcs map[string]any) (string, error) {
	names := yaegi2SortedKeys(funcs)
	p := newYaegi2TypePrinter()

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
