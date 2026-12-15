package vweb_dynamic

// 原生符号表（宿主编译进来的第三方包）在 Yaegi v2 里的接入。
//
// v2 的类型检查器只认两处类型信息：内嵌的标准库类型（stdtypes）和磁盘上的
// 包源码（vm/srcload.go 的 ImportFrom）。vm.Package 里的 Types 只用于运行期
// 把具名类型映射到 reflect.Type，不参与类型检查。所以让页面 import 一个
// "只有符号表"的包，需要三件事：
//
//  1. vm.RegisterNativePackage：提供运行期的函数、类型、变量；
//  2. <GoPath>/src/<path> 下的包源码，或本文件生成的"声明桩"（只有声明、
//     没有函数体，等价于汇编实现）：给类型检查器看；
//  3. Options.Modes[path] = vm.ModeNative：让 VM 走符号表而不是解释源码。
//
// Yaegi2.Native 把这三件事一起做掉：Parse 时注册符号表、按符号表生成声明桩
// （目录里已有 .go 源码时不生成、不覆盖），并把该包设为 ModeNative。
//
// 声明桩必须和原生类型对得上，否则不是报错而是读到错值：
//   - 函数签名（参数、返回值）必须一致；
//   - 结构体字段按"下标"访问（vm/exec.go 的 OpField: s.Field(C)），所以字段
//     顺序、名字、类型必须与原生一致；桩里的未导出字段也保留，正是为了对齐下标；
//   - 页面用到的方法必须在桩里声明（实现来自原生类型）；
//   - 常量：vm.Package 没有常量表，桩里也不会出现（需要时请自行在源码里写）；
//   - 接口类型的参数/返回值需要 Wrappers（aotgen 生成），本生成器不产生；
//   - 泛型函数没有 reflect.Value，进不了符号表。

import (
	"fmt"
	"go/format"
	"go/token"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/traefik/yaegi/v2/vm"
)

// yaegi2NativeStubFile 是生成的声明桩文件名（不能以 "." 或 "_" 开头，
// 否则 go/build 会忽略它）。
const yaegi2NativeStubFile = "zz_vweb_dynamic_native.go"

// Yaegi2Native 声明一个"以原生符号表提供"的包。
//
// 页面可以像普通包一样 import 它，实际执行的是宿主注册的原生函数：
// 不解释源码、不需要把源码树放进 GoPath（声明桩由本包生成）。
//
// 注意：安全模式（Yaegi2.Host 不为 nil）下，AOT 打开时 Yaegi2CheckOptions
// 不允许对"有 AOT 副本的包"用 ModeNative：native 包看不到页面类型的方法。
// 本包不 import 任何 AOT 副本（不带 aot/all），所以只有宿主自己注册了副本的
// 包会撞上这条规则；没注册副本的包（yaml.v3、toml、cast、mapstructure、
// validator 等）用 ModeNative 没有任何限制。
//
// 符号表里若引用了别的第三方包的类型（例如结构体字段是另一个库的类型），
// 那个包也必须有源码或同样用 Yaegi2.Native 提供，否则声明桩 import 不到它。
type Yaegi2Native struct {
	// Name 是包名（页面里 pkg.F 的那个 pkg）。为空时自动推断：优先用符号表里
	// 某个具名类型的 reflect 名字（"yaml.Node" -> "yaml"），否则用 import
	// path 末段。
	Name string

	// Table 是原生符号表，Table.Path 必填（页面的 import path）。
	Table *vm.Package
}

// Yaegi2NativeFromExports 把 v1 的 interp.Exports（例如
// github.com/456vv/x/vweb_dynamic/yaegi_lib 的 Symbols）转成 v2 的原生符号表声明，
// 可以直接赋给 Yaegi2.Native。
//
// key 是 yaegi extract 的约定 "import/path/pkgname"，值有三种形态：
//
//	reflect.ValueOf(fn)         -> Funcs
//	reflect.ValueOf((*T)(nil))  -> Types（取指针的 Elem）
//	reflect.ValueOf(&X).Elem()  -> Vars（取 Addr，得到指向变量的指针）
//
// 其余（常量等不可寻址的值）放进 Vars 的一份副本：页面读到的值与常量相同，
// 但写入不会生效（v2 的 vm.Package 没有常量表）。
func Yaegi2NativeFromExports(exports map[string]map[string]reflect.Value) []*Yaegi2Native {
	keys := yaegi2SortedKeys(exports)
	out := make([]*Yaegi2Native, 0, len(keys))
	for _, key := range keys {
		syms := exports[key]
		i := strings.LastIndexByte(key, '/')
		if i <= 0 || i == len(key)-1 {
			log.Printf("yaegi2: native export %q: want import/path/pkgname, skipped\n", key)
			continue
		}
		path, pkgName := key[:i], key[i+1:]

		table := &vm.Package{
			Path:  path,
			Funcs: make(map[string]reflect.Value),
			Types: make(map[string]reflect.Type),
			Vars:  make(map[string]reflect.Value),
		}
		for _, name := range yaegi2SortedKeys(syms) {
			v := syms[name]
			switch {
			case !v.IsValid():
				log.Printf("yaegi2: native export %s.%s: invalid value, skipped\n", path, name)
			case v.Kind() == reflect.Func:
				table.Funcs[name] = v
			case v.Kind() == reflect.Pointer && v.IsNil():
				table.Types[name] = v.Type().Elem()
			case v.CanAddr():
				table.Vars[name] = v.Addr()
			default:
				// 常量：放进一份可寻址的副本（只读语义）
				c := reflect.New(v.Type()).Elem()
				c.Set(v)
				table.Vars[name] = c.Addr()
			}
		}
		out = append(out, &Yaegi2Native{Name: pkgName, Table: table})
	}
	return out
}

// yaegi2NativeReg 记录已注册的表（import path -> *vm.Package）：
// vm.RegisterNativePackage 是进程级全局的，同一个表不重复注册。
var yaegi2NativeReg sync.Map

// prepareNative 注册原生符号表、生成声明桩，返回这些包需要的载入模式。
func (T *Yaegi2) prepareNative(goPath string) (map[string]vm.Mode, error) {
	if len(T.Native) == 0 {
		return nil, nil
	}
	modes := make(map[string]vm.Mode, len(T.Native))
	for i, n := range T.Native {
		if n == nil || n.Table == nil {
			return nil, fmt.Errorf("yaegi2: Yaegi2.Native[%d]: nil table", i)
		}
		p := n.Table
		if p.Path == "" {
			return nil, fmt.Errorf("yaegi2: Yaegi2.Native[%d]: table without Path", i)
		}
		if old, ok := yaegi2NativeReg.Load(p.Path); !ok || old.(*vm.Package) != p {
			vm.RegisterNativePackage(p)
			yaegi2NativeReg.Store(p.Path, p)
		}

		name := n.Name
		if name == "" {
			name = yaegi2NativePkgName(p)
		}
		if err := yaegi2WriteNativeStub(goPath, p, name); err != nil {
			return nil, err
		}
		modes[p.Path] = vm.ModeNative
	}
	return modes, nil
}

// yaegi2NativePkgName 推断包的源码名（不是 import path）。
// reflect 的具名类型名字形如 "yaml.Node"，前缀就是源码里的包名。
func yaegi2NativePkgName(p *vm.Package) string {
	if n := yaegi2PkgNameFromTypes(p); n != "" {
		return n
	}
	for _, name := range yaegi2SortedKeys(p.Funcs) {
		if n := yaegi2PkgNameFromSignature(p.Funcs[name]); n != "" {
			return n
		}
	}
	for _, name := range yaegi2SortedKeys(p.Vars) {
		if n := yaegi2PkgNameFromValue(p.Vars[name]); n != "" {
			return n
		}
	}
	return yaegi2Ident(yaegi2PkgBase(p.Path))
}

// yaegi2PkgNameFromTypes 从符号表的类型里取包名：
// 优先用 PkgPath 就是页面 import path 的类型（natsyms 那种表），
// 其次才用其它（宿主编译时的包路径可能与页面 import 的路径不同）。
func yaegi2PkgNameFromTypes(p *vm.Package) string {
	var fallback string
	for _, name := range yaegi2SortedKeys(p.Types) {
		t := p.Types[name]
		n := yaegi2ReflectPkgName(t, name)
		if n == "" {
			continue
		}
		if t.PkgPath() == p.Path { // n != "" 已保证 t 非 nil
			return n
		}
		if fallback == "" {
			fallback = n
		}
	}
	return fallback
}

// yaegi2PkgNameFromSignature 从函数签名的类型里取包名。
func yaegi2PkgNameFromSignature(v reflect.Value) string {
	if !v.IsValid() || v.Kind() != reflect.Func {
		return ""
	}
	t := v.Type()
	for i := 0; i < t.NumIn(); i++ {
		if n := yaegi2ReflectPkgName(t.In(i), ""); n != "" {
			return n
		}
	}
	for i := 0; i < t.NumOut(); i++ {
		if n := yaegi2ReflectPkgName(t.Out(i), ""); n != "" {
			return n
		}
	}
	return ""
}

// yaegi2PkgNameFromValue 从变量值的类型里取包名。
func yaegi2PkgNameFromValue(v reflect.Value) string {
	if !v.IsValid() {
		return ""
	}
	t := v.Type()
	if t.Kind() == reflect.Pointer && !v.IsNil() {
		t = t.Elem()
	}
	return yaegi2ReflectPkgName(t, "")
}

// yaegi2ReflectPkgName 从 reflect 的类型名字（"yaml.Node"）里取包名。
// name 为期望的类型名（空表示从 t.Name() 取）。
func yaegi2ReflectPkgName(t reflect.Type, name string) string {
	if t == nil {
		return ""
	}
	if name == "" {
		name = t.Name()
	}
	path := t.PkgPath()
	if name == "" || path == "" {
		return ""
	}
	pkg, ok := strings.CutSuffix(t.String(), "."+name)
	if !ok || pkg == "" || pkg == path || !token.IsIdentifier(pkg) {
		return ""
	}
	return pkg
}

// yaegi2Ident 把 s 变成合法的 Go 标识符（尽力而为）。
func yaegi2Ident(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "pkg"
	}
	if '0' <= out[0] && out[0] <= '9' {
		out = "pkg" + out
	}
	return out
}

// yaegi2WriteNativeStub 把声明桩写到 <GoPath>/src/<path>/。
// 目录里已有 .go 源码（真源码）时不写、不删、不覆盖。
func yaegi2WriteNativeStub(goPath string, p *vm.Package, pkgName string) error {
	dir := filepath.Join(goPath, "src", filepath.FromSlash(p.Path))

	lock := yaegi2PageLock(dir)
	lock.Lock()
	defer lock.Unlock()

	ents, err := os.ReadDir(dir)
	switch {
	case err == nil:
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			if e.Name() == yaegi2NativeStubFile {
				continue // 本包上次生成的桩，可以重写
			}
			// 已有真源码：让类型检查看真的，运行期照样走原生表。
			return nil
		}
	case !os.IsNotExist(err):
		return err
	}

	src, warns, err := yaegi2GenNativeStub(p, pkgName)
	for _, w := range warns {
		log.Printf("yaegi2: native %s: %s\n", p.Path, w)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	path := filepath.Join(dir, yaegi2NativeStubFile)
	if old, err := os.ReadFile(path); err == nil && string(old) == src {
		return nil
	}
	return os.WriteFile(path, []byte(src), 0o666)
}

// yaegi2SelfPaths 返回"算作目标包自己"的 import path 集合：
// 页面 import 的路径，以及符号表里那些名字与表项一致的具名类型所在的路径
// （宿主编译时的包路径可能与页面 import 的路径不同）。
func yaegi2SelfPaths(p *vm.Package) map[string]bool {
	selfs := map[string]bool{p.Path: true}
	for name, t := range p.Types {
		if t != nil && t.Name() == name && t.PkgPath() != "" {
			selfs[t.PkgPath()] = true
		}
	}
	return selfs
}

// yaegi2GenNativeStub 由原生符号表生成声明桩源码。
func yaegi2GenNativeStub(p *vm.Package, pkgName string) (string, []string, error) {
	known := make(map[string]bool, len(p.Types))
	for name := range p.Types {
		known[name] = true
	}
	pr := &yaegi2TypePrinter{
		selfs:   yaegi2SelfPaths(p),
		known:   known,
		forward: make(map[string]bool),
		imports: make(map[string]string),
		used:    make(map[string]string),
	}
	var decls, warns []string

	// 类型与方法
	for _, name := range yaegi2SortedKeys(p.Types) {
		t := p.Types[name]
		if t == nil {
			warns = append(warns, fmt.Sprintf("type %s: no reflect.Type", name))
			continue
		}
		d, err := pr.typeDecl(name, t)
		if err != nil {
			warns = append(warns, fmt.Sprintf("type %s: %v", name, err))
			continue
		}
		decls = append(decls, d)
		md, mw := pr.methodDecls(name, t)
		warns = append(warns, mw...)
		decls = append(decls, md...)
	}

	// 包级变量（表里存的是变量的指针）
	for _, name := range yaegi2SortedKeys(p.Vars) {
		v := p.Vars[name]
		if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() {
			warns = append(warns, fmt.Sprintf("var %s: not a pointer to the variable", name))
			continue
		}
		d, err := pr.varDecl(name, v.Type().Elem())
		if err != nil {
			warns = append(warns, fmt.Sprintf("var %s: %v", name, err))
			continue
		}
		decls = append(decls, d)
	}

	// 函数
	for _, name := range yaegi2SortedKeys(p.Funcs) {
		v := p.Funcs[name]
		if !v.IsValid() || v.Kind() != reflect.Func {
			warns = append(warns, fmt.Sprintf("func %s: not a function", name))
			continue
		}
		d, err := pr.decl(name, v.Type())
		if err != nil {
			warns = append(warns, fmt.Sprintf("func %s: %v", name, err))
			continue
		}
		decls = append(decls, d)
	}

	// 同包里没进符号表的未导出类型：补占位声明，让引用它的声明能编译。
	for _, name := range yaegi2SortedKeys(pr.forward) {
		decls = append(decls, "type "+name+" struct{}")
	}

	var b strings.Builder
	b.WriteString("// Code generated by vweb_dynamic for Yaegi v2. DO NOT EDIT.\n")
	b.WriteString("//\n")
	b.WriteString("// 本文件只有声明、没有函数体：实现由宿主注册的原生符号表提供\n")
	b.WriteString("// （vm.RegisterNativePackage / vweb_dynamic.Yaegi2.Native）。\n\n")
	b.WriteString("package " + pkgName + "\n")
	b.WriteString(pr.importBlock())
	if len(decls) > 0 {
		b.WriteString("\n")
		b.WriteString(strings.Join(decls, "\n\n"))
		b.WriteString("\n")
	}

	src, err := format.Source([]byte(b.String()))
	warns = append(warns, pr.warns...)
	if err != nil {
		return "", warns, fmt.Errorf("yaegi2: format native stub for %s: %w\n%s", p.Path, err, b.String())
	}
	return string(src), warns, nil
}

// importBlock 打印 import 段（空时返回 ""）。
func (p *yaegi2TypePrinter) importBlock() string {
	if len(p.imports) == 0 {
		return ""
	}
	paths := make([]string, 0, len(p.imports))
	for path := range p.imports {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var b strings.Builder
	b.WriteString("\nimport (\n")
	for _, path := range paths {
		alias := p.imports[path]
		if alias == yaegi2PkgBase(path) {
			b.WriteString("\t" + strconv.Quote(path) + "\n")
		} else {
			b.WriteString("\t" + alias + " " + strconv.Quote(path) + "\n")
		}
	}
	b.WriteString(")\n")
	return b.String()
}

// yaegi2SortedKeys 返回 map 的有序键（生成结果稳定）。
func yaegi2SortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
