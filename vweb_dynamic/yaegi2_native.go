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

// yaegi2PlaceholderStubFile 是历史版本写到站点目录的最小占位声明文件名。
const yaegi2PlaceholderStubFile = "zz_vweb_dynamic_placeholder.go"

// yaegi2PlaceholderSet 收集生成声明桩时遇到、但 GoPath 下没有源码的第三方
// 类型。它们不会写盘，而是作为最小声明源码加入内存 SourceProvider（兼容兜底）。
type yaegi2PlaceholderSet struct {
	mu   sync.Mutex
	pkgs map[string]*yaegi2PlaceholderPkg
}

type yaegi2PlaceholderPkg struct {
	name  string
	types map[string]reflect.Type
}

func newYaegi2PlaceholderSet() *yaegi2PlaceholderSet {
	return &yaegi2PlaceholderSet{pkgs: make(map[string]*yaegi2PlaceholderPkg)}
}

func (s *yaegi2PlaceholderSet) add(path, pkgName, typeName string, t reflect.Type) {
	if s == nil || path == "" || typeName == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pkg := s.pkgs[path]
	if pkg == nil {
		pkg = &yaegi2PlaceholderPkg{name: pkgName, types: make(map[string]reflect.Type)}
		s.pkgs[path] = pkg
	}
	if pkg.name == "" {
		pkg.name = pkgName
	}
	if _, ok := pkg.types[typeName]; !ok {
		pkg.types[typeName] = t
	}
}

// yaegi2ThirdPartyPath 判断 import path 是否可能来自第三方（标准库首段无域名点）。
func yaegi2ThirdPartyPath(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return strings.Contains(first, ".")
}

// yaegi2PathHasRealSource 报告 GoPath 下该路径是否已有真实源码。
// 忽略旧版本自动生成的声明桩/占位文件，避免它们挡住内存声明。
func yaegi2PathHasRealSource(goPath, path string) bool {
	if goPath == "" || path == "" {
		return false
	}
	dir := filepath.Join(goPath, "src", filepath.FromSlash(path))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		switch e.Name() {
		case yaegi2NativeStubFile, yaegi2PlaceholderStubFile:
			continue
		}
		return true
	}
	return false
}

// yaegi2PlaceholderTypeDecl 为缺失的第三方类型生成最小声明。
func yaegi2PlaceholderTypeDecl(name string, t reflect.Type) string {
	if t == nil {
		return "type " + name + " struct{}"
	}
	switch t.Kind() {
	case reflect.Interface:
		return "type " + name + " interface{}"
	case reflect.Struct:
		return "type " + name + " struct{}"
	case reflect.Bool:
		return "type " + name + " bool"
	case reflect.Int:
		return "type " + name + " int"
	case reflect.Int8:
		return "type " + name + " int8"
	case reflect.Int16:
		return "type " + name + " int16"
	case reflect.Int32:
		return "type " + name + " int32"
	case reflect.Int64:
		return "type " + name + " int64"
	case reflect.Uint:
		return "type " + name + " uint"
	case reflect.Uint8:
		return "type " + name + " uint8"
	case reflect.Uint16:
		return "type " + name + " uint16"
	case reflect.Uint32:
		return "type " + name + " uint32"
	case reflect.Uint64:
		return "type " + name + " uint64"
	case reflect.Uintptr:
		return "type " + name + " uintptr"
	case reflect.Float32:
		return "type " + name + " float32"
	case reflect.Float64:
		return "type " + name + " float64"
	case reflect.Complex64:
		return "type " + name + " complex64"
	case reflect.Complex128:
		return "type " + name + " complex128"
	case reflect.String:
		return "type " + name + " string"
	case reflect.Slice:
		return "type " + name + " []any"
	case reflect.Array:
		return "type " + name + " [" + strconv.Itoa(t.Len()) + "]any"
	case reflect.Map:
		return "type " + name + " map[any]any"
	case reflect.Chan:
		return "type " + name + " chan any"
	case reflect.Func:
		return "type " + name + " func()"
	case reflect.Pointer:
		return "type " + name + " *any"
	}
	return "type " + name + " struct{}"
}

// sources 返回 import path -> 最小占位声明源码（内存提供，不写盘）。
func (s *yaegi2PlaceholderSet) sources() map[string]string {
	out := make(map[string]string)
	for _, path := range s.paths() {
		if src, ok := s.source(path); ok {
			out[path] = src
		}
	}
	return out
}

// paths 返回已收集的 import path（有序）。
func (s *yaegi2PlaceholderSet) paths() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return yaegi2SortedKeys(s.pkgs)
}

// copy 返回某个占位包的副本（没有时返回 nil），渲染时就不用一直持锁。
func (s *yaegi2PlaceholderSet) copy(path string) *yaegi2PlaceholderPkg {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pkg := s.pkgs[path]
	if pkg == nil {
		return nil
	}
	types := make(map[string]reflect.Type, len(pkg.types))
	maps.Copy(types, pkg.types)
	return &yaegi2PlaceholderPkg{name: pkg.name, types: types}
}

// source 返回某个 import path 的最小占位声明（没有时 ok 为 false）。
func (s *yaegi2PlaceholderSet) source(path string) (string, bool) {
	return yaegi2PlaceholderSource(path, s.copy(path))
}

// has 报告某个 import path 是否已经有占位声明。
func (s *yaegi2PlaceholderSet) has(path string) bool {
	pkg := s.copy(path)
	return pkg != nil && len(pkg.types) > 0
}

// yaegi2PlaceholderSource 生成一个最小占位声明包的源码。
func yaegi2PlaceholderSource(path string, pkg *yaegi2PlaceholderPkg) (string, bool) {
	if pkg == nil || len(pkg.types) == 0 {
		return "", false
	}
	name := pkg.name
	if name == "" {
		name = yaegi2Ident(yaegi2PkgBase(path))
	}
	var b strings.Builder
	b.WriteString("// Code generated by vweb_dynamic for Yaegi v2. DO NOT EDIT.\n")
	b.WriteString("//\n")
	b.WriteString("// 最小占位声明：GoPath 下没有该第三方包的源码，仅用于类型检查。\n")
	b.WriteString("// 页面不要直接使用该包的 API（没有真实的字段、方法和实现）。\n\n")
	b.WriteString("package " + name + "\n\n")
	for _, tn := range yaegi2SortedKeys(pkg.types) {
		b.WriteString(yaegi2PlaceholderTypeDecl(tn, pkg.types[tn]) + "\n")
	}
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		// 生成的声明都是最简单的形式，正常不会失败；保底使用原文。
		src = []byte(b.String())
	}
	return string(src), true
}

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
			Path:     path,
			Funcs:    make(map[string]reflect.Value),
			Types:    make(map[string]reflect.Type),
			Vars:     make(map[string]reflect.Value),
			Wrappers: make(map[string]reflect.Type),
		}
		for _, name := range yaegi2SortedKeys(syms) {
			v := syms[name]
			// v1 的 yaegi_lib 把接口包装类型注册成 "_Doter"、" _Conn" 这类
			// 下划线开头的符号。它们是 v2 Package.Wrappers 的输入，不是
			// 页面可引用的导出类型：放进 Wrappers，并从 Types 中排除，避免
			// 声明桩生成对 yaegi_lib 的 import。
			if strings.HasPrefix(name, "_") {
				if v.IsValid() && v.Kind() == reflect.Pointer && v.IsNil() &&
					v.Type().Elem().Kind() == reflect.Struct {
					if iface := strings.TrimPrefix(name, "_"); iface != "" {
						table.Wrappers[iface] = v.Type().Elem()
					}
				}
				continue
			}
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

// prepareNative 注册原生符号表，并返回载入模式与内存声明源码提供器。
func (T *Yaegi2) prepareNative(goPath string) (map[string]vm.Mode, func(string) (string, []byte, bool), error) {
	if len(T.Native) == 0 {
		return nil, nil, nil
	}
	nativePaths := make(map[string]bool, len(T.Native))
	for i, n := range T.Native {
		if n == nil || n.Table == nil {
			return nil, nil, fmt.Errorf("yaegi2: Yaegi2.Native[%d]: nil table", i)
		}
		if n.Table.Path == "" {
			return nil, nil, fmt.Errorf("yaegi2: Yaegi2.Native[%d]: table without Path", i)
		}
		nativePaths[n.Table.Path] = true
	}

	placeholders := newYaegi2PlaceholderSet()
	dynamicDecls := make(map[string]string)

	available := func(path string) bool {
		if nativePaths[path] || !yaegi2ThirdPartyPath(path) {
			return true
		}
		if dynamicDecls[path] != "" || yaegi2DefaultPlaceholders.has(path) {
			return true
		}
		return yaegi2PathHasRealSource(goPath, path)
	}

	register := func(p *vm.Package) {
		if old, ok := yaegi2NativeReg.Load(p.Path); !ok || old.(*vm.Package) != p {
			vm.RegisterNativePackage(p)
			yaegi2NativeReg.Store(p.Path, p)
		}
	}

	modes := make(map[string]vm.Mode, len(T.Native))
	for _, n := range T.Native {
		p := n.Table
		// 默认原生库的声明按需生成：provider 里用到哪个包才调 yaegi2DefaultDecl，
		// 这里不为页面没 import 的包付生成代价。宿主自己注册的表（含给默认库
		// 某个 path 换了一张表的情况）仍然在这里按当前站点生成。
		if def := yaegi2DefaultNatives[p.Path]; def != nil && def.Table == p {
			register(p)
			modes[p.Path] = vm.ModeNative
			continue
		}
		name := n.Name
		if name == "" {
			name = yaegi2NativePkgName(p)
		}
		s, warns, err := yaegi2GenNativeStubWith(p, name, available, placeholders)
		for _, w := range warns {
			log.Printf("yaegi2: native %s: %s\n", p.Path, w)
		}
		if err != nil {
			return nil, nil, err
		}
		dynamicDecls[p.Path] = s
		register(p)
		modes[p.Path] = vm.ModeNative
	}

	for path, src := range placeholders.sources() {
		if dynamicDecls[path] == "" {
			dynamicDecls[path] = src
		}
	}

	provider := func(path string) (string, []byte, bool) {
		if yaegi2PathHasRealSource(goPath, path) {
			return "", nil, false
		}
		if s, ok := dynamicDecls[path]; ok {
			return "", []byte(s), true
		}
		// 默认原生库：用到哪个包生成哪个（结果与 GoPath 无关，进程内缓存）。
		if s, ok := yaegi2DefaultDecl(path); ok {
			return "", []byte(s), true
		}
		// 默认库声明里引用到、GoPath 下又没有源码的第三方类型：最小占位声明。
		if s, ok := yaegi2DefaultPlaceholders.source(path); ok {
			return "", []byte(s), true
		}
		return "", nil, false
	}
	return modes, provider, nil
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
			if e.Name() == yaegi2NativeStubFile || e.Name() == yaegi2PlaceholderStubFile {
				continue // 本包上次生成的桩/占位，可以重写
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
	return yaegi2GenNativeStubWith(p, pkgName, nil, nil)
}

func yaegi2GenNativeStubWith(p *vm.Package, pkgName string,
	available func(string) bool, missing *yaegi2PlaceholderSet) (string, []string, error) {
	known := make(map[string]bool, len(p.Types))
	for name := range p.Types {
		known[name] = true
	}
	pr := &yaegi2TypePrinter{
		selfs:     yaegi2SelfPaths(p),
		known:     known,
		forward:   make(map[string]bool),
		imports:   make(map[string]string),
		used:      make(map[string]string),
		pkgNames:  make(map[string]string),
		available: available,
		missing:   missing,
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
