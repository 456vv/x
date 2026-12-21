package vweb_dynamic

// 反射类型 → Go 声明源码。
//
// Yaegi v2 的类型检查器只认源码（磁盘上的包，或本包生成的内存声明），
// 所以把宿主编译进来的类型交给页面时，只能把 reflect.Type 重新打印成 Go 语法：
//
//   - 结构体字段必须按原生顺序、原生名字、原生类型逐个列出：VM 取字段是按
//     下标（vm/exec.go 的 OpField: s.Field(C)），顺序错了不是报错而是静默读到
//     别的字段；
//   - 函数与方法只打印签名，实现来自原生符号表（vm.RegisterNativePackage）；
//   - import 按需收集，别名冲突时加下划线，生成结果稳定（map 一律有序遍历）。

import (
	"fmt"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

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

// newYaegi2TypePrinter 返回一个空的打印器（生成 this 包时用）。
func newYaegi2TypePrinter() *yaegi2TypePrinter {
	return &yaegi2TypePrinter{
		imports:  make(map[string]string),
		used:     make(map[string]string),
		pkgNames: make(map[string]string),
		forward:  make(map[string]bool),
	}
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
	a := yaegi2Ident(name) // 空名与数字开头都已处理成合法标识符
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
	params, err := p.params(t, 0, true)
	if err != nil {
		return "", err
	}
	results, err := p.results(t)
	if err != nil {
		return "", err
	}
	return "func " + name + "(" + params + ")" + results, nil
}

// sig 打印函数签名（skip 为跳过的前置参数个数，用于方法接收者）。
func (p *yaegi2TypePrinter) sig(t reflect.Type, skip int) (string, error) {
	params, err := p.params(t, skip, false)
	if err != nil {
		return "", err
	}
	results, err := p.results(t)
	if err != nil {
		return "", err
	}
	return "(" + params + ")" + results, nil
}

// params 打印参数类型列表；named 为 true 时带 a0、a1 名字（声明用），
// skip 跳过前置参数（方法的接收者）。
func (p *yaegi2TypePrinter) params(t reflect.Type, skip int, named bool) (string, error) {
	var b strings.Builder
	for i := skip; i < t.NumIn(); i++ {
		if i > skip {
			b.WriteString(", ")
		}
		if named {
			b.WriteString("a" + strconv.Itoa(i) + " ")
		}
		in := t.In(i)
		if t.IsVariadic() && i == t.NumIn()-1 {
			b.WriteString("...")
			in = in.Elem()
		}
		e, err := p.typ(in)
		if err != nil {
			return "", err
		}
		b.WriteString(e)
	}
	return b.String(), nil
}

// results 打印返回值列表（无返回值时为空串，单个返回值不带括号）。
func (p *yaegi2TypePrinter) results(t reflect.Type) (string, error) {
	switch t.NumOut() {
	case 0:
		return "", nil
	case 1:
		e, err := p.typ(t.Out(0))
		if err != nil {
			return "", err
		}
		return " " + e, nil
	}

	var b strings.Builder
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
	return b.String(), nil
}

// typ 打印类型 t。
func (p *yaegi2TypePrinter) typ(t reflect.Type) (string, error) {
	if t == nil {
		return "any", nil
	}
	name := t.Name()
	if name == "" { // 未命名类型：按底层结构打印
		return p.kindTyp(t)
	}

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

	// 命名类型：带包路径的加包别名，内建命名类型（error 等）直接使用名字
	pkg := t.PkgPath()
	if pkg == "" {
		return name, nil
	}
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
		if !token.IsExported(name) {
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
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '_' || c == '/' || c == '.' || c == '-'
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
		if !strings.ContainsRune(pre, '/') && yaegi2HasUpper(pre) {
			continue
		}
		return pre, suf, true
	}
	return "", "", false
}

// yaegi2HasUpper 报告 s 里是否有大写字母。
func yaegi2HasUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

// yaegi2BasicTyp 是直接写名字的内建类型。
var yaegi2BasicTyp = map[reflect.Kind]string{
	reflect.Bool:       "bool",
	reflect.Int:        "int",
	reflect.Int8:       "int8",
	reflect.Int16:      "int16",
	reflect.Int32:      "int32",
	reflect.Int64:      "int64",
	reflect.Uint:       "uint",
	reflect.Uint8:      "uint8",
	reflect.Uint16:     "uint16",
	reflect.Uint32:     "uint32",
	reflect.Uint64:     "uint64",
	reflect.Uintptr:    "uintptr",
	reflect.Float32:    "float32",
	reflect.Float64:    "float64",
	reflect.Complex64:  "complex64",
	reflect.Complex128: "complex128",
	reflect.String:     "string",
}

// kindTyp 打印 t 的底层类型（不看 t 自己的名字，用于 "type X <底层>"）。
func (p *yaegi2TypePrinter) kindTyp(t reflect.Type) (string, error) {
	if s, ok := yaegi2BasicTyp[t.Kind()]; ok {
		return s, nil
	}
	switch t.Kind() {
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
		return p.interfaceTyp(t)
	case reflect.Struct:
		return p.structTyp(t)
	}
	return "", fmt.Errorf("unsupported type %s", t)
}

// interfaceTyp 打印接口类型。
func (p *yaegi2TypePrinter) interfaceTyp(t reflect.Type) (string, error) {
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
		b.WriteString("\t" + m.Name + sig + "\n")
	}
	b.WriteString("}")
	return b.String(), nil
}

// structTyp 打印结构体类型（字段按原生下标顺序）。
func (p *yaegi2TypePrinter) structTyp(t reflect.Type) (string, error) {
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
		sig, err := p.sig(m.Type, 1) // 第 0 个参数是接收者
		if err != nil {
			warn = append(warn, fmt.Sprintf("method %s.%s: %v", recv, m.Name, err))
			return
		}
		r := recv
		if ptr {
			r = "*" + recv
		}
		out = append(out, "func (x "+r+") "+m.Name+sig)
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

// importBlock 打印 import 段（空时返回 ""）。
func (p *yaegi2TypePrinter) importBlock() string {
	if len(p.imports) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nimport (\n")
	for _, path := range yaegi2SortedKeys(p.imports) {
		b.WriteString("\t")
		if alias := p.imports[path]; alias != yaegi2PkgBase(path) {
			b.WriteString(alias + " ")
		}
		b.WriteString(strconv.Quote(path) + "\n")
	}
	b.WriteString(")\n")
	return b.String()
}

// yaegi2PkgBase 返回 import path 的默认包名（最后一段）。
func yaegi2PkgBase(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// yaegi2Ident 把 s 变成合法的 Go 标识符（尽力而为）。
func yaegi2Ident(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 3)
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

// yaegi2SortedKeys 返回 map 的有序键（生成结果稳定）。
func yaegi2SortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
