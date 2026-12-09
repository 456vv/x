package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/456vv/vweb/v3"
	"github.com/456vv/x/vweb_dynamic/internal/template"
)

// Template 并发安全说明：
//   - 同一 *Template 实例在 Parse / ParseFile / ParseText / SetPath 等写操作期间
//     不得被其他 goroutine 并发调用 Execute。
//   - 解析完成后，多个 goroutine 可安全并发调用 Execute（模板引擎本身支持）。
//
// 引擎说明：使用 internal/template（text/template 的分支），在保持标准语法的
// 基础上额外支持：
//   - 函数与方法多返回值：{{$a, $b := A()}}
//   - {{loose}}：函数返回 error 不再中止执行，单值处多值取第一个
//   - {{return}}：结束当前模板的执行
type Template struct {
	rootPath  string // 文件目录
	pagePath  string // 文件名称
	entryName string

	fileName string
	t        *template.Template
	mu       sync.RWMutex
}

func (T *Template) ParseText(name, content string) error {
	T.fileName = name
	r := strings.NewReader(content)
	return T.Parse(r)
}

func (T *Template) ParseFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}

	defer file.Close()
	T.fileName = filepath.Base(path)
	return T.Parse(file)
}

func (T *Template) SetPath(root, page string) {
	T.mu.Lock()
	defer T.mu.Unlock()

	T.rootPath = root
	T.pagePath = page
	T.fileName = filepath.Base(page)
}

func (T *Template) Parse(r io.Reader) error {
	T.mu.Lock()
	defer T.mu.Unlock()

	buf := bytes.NewBuffer(nil)
	if _, err := buf.ReadFrom(r); err != nil {
		return err // 显式处理 ReadFrom 错误，避免静默失败
	}

	// 解析文件头和主体数据
	l := fileHeaderLine(buf)
	h := parseTemplateHeader(l)
	libs, err := h.OpenFile(T.rootPath, T.pagePath)
	if err != nil {
		return err
	}
	// 解析主体内容
	cs := T.format(h.DelimLeft, h.DelimRight, buf.String())

	// 模板文件内容载入Tmplate
	t := template.New(T.fileName)
	t.Delims(h.DelimLeft, h.DelimRight)
	// 关掉解析期的「函数必须已定义」校验：页面可以在运行期用
	// TemplateExtend.Register 注册模板函数，所以解析时可能还不存在。
	// 未定义的函数会在执行期报 "xxx" is not a defined function。
	t.ParseMode(template.SkipFuncCheck)
	// 引擎不再要求 (T) 或 (T, error) 的签名：0 返回值、多返回值都可注册。
	t.Funcs(TemplateFunc)
	_, err = t.Parse(cs)
	if err != nil {
		return err
	}

	// 解析子内容
	nt, err := T.loadTmpl(t, h.DelimLeft, h.DelimRight, libs)
	if err == nil {
		T.t = nt
	}
	return err
}

func (T *Template) Execute(entryName string, out io.Writer, in ...any) error {
	var ctx context.Context
	if len(in) > 0 {
		if dot, ok := in[0].(vweb.DotContexter); ok {
			ctx = dot.Context()
		}
	}
	// 注意：这里必须展开 in，否则 ExecuteContext 会再包一层，
	// 模板点变成 [[arg...]]（与其它五个引擎的行为不一致）。
	return T.ExecuteContext(ctx, entryName, out, in...)
}

func (T *Template) ExecuteContext(ctx context.Context, entryName string, out io.Writer, in ...any) error {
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

	if T.t == nil {
		return errTemplateNotParse
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// 执行模板
	var inArg any = in
	if len(in) > 0 {
		if dot, ok := in[0].(vweb.DotContexter); ok {
			dot.WithContext(context.WithValue(ctx, templateContextKey, newTemplateExtend(T.t)))
		}
		if len(in) == 1 {
			inArg = in[0]
		}
	}

	return T.t.ExecuteTemplate(out, T.fileName, inArg)
}

func (T *Template) Close() error {
	T.t = nil
	return nil
}

// loadTmpl 模本载入
// 在父模板为 nil 时提前返回；对子模板解析错误保持原行为。
func (T *Template) loadTmpl(t *template.Template, delimLeft, delimRight string, f map[string]string) (*template.Template, error) {
	if t == nil {
		return nil, errors.New("the parent template is nil")
	}
	for k, v := range f {
		tmpl := t.New(k)
		v = T.format(delimLeft, delimRight, v)
		if _, err := tmpl.Parse(v); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// format 语法整合
// 1. 修正换行符检测逻辑，确保优先使用 \r\n，其次 \n，最后 \r；2. 优化语法整合函数，实现
// 统一换行符处理逻辑，减少中间切片与重复 Trim，提升可读性与跨平台稳定性；保持原有“{{ ... }}”自动包裹行为。
func (T *Template) format(delimLeft, delimRight, c string) string {
	if delimLeft == "" {
		delimLeft = "{{"
	}
	if delimRight == "" {
		delimRight = "}}"
	}

	// 检测实际使用的换行符，优先 \r\n，其次 \n，最后 \r
	var lineSep string
	switch {
	case strings.Contains(c, "\r\n"):
		lineSep = "\r\n"
	case strings.Contains(c, "\n"):
		lineSep = "\n"
	case strings.Contains(c, "\r"):
		lineSep = "\r"
	default:
		// 无换行符，直接返回
		return c
	}

	var bytesBuffer strings.Builder
	clines := strings.Split(c, lineSep)
	clinesL := len(clines) - 1
	syntax := false

	for k, cline := range clines {
		clineTrim := strings.Trim(cline, " \t")
		leftHas := strings.HasSuffix(clineTrim, delimLeft)
		rightHas := strings.HasPrefix(clineTrim, delimRight)

		switch {
		case leftHas && rightHas:
			// 格式：\r\n    }}abcx{{
			clineTrim = strings.TrimPrefix(clineTrim, delimRight)
			clineTrim = strings.TrimSuffix(clineTrim, delimLeft)
			bytesBuffer.WriteString(clineTrim)
			syntax = true
			continue
		case leftHas:
			// 格式：abcx{{
			cline = strings.TrimRight(cline, " \t")
			cline = strings.TrimSuffix(cline, delimLeft)
			bytesBuffer.WriteString(cline)
			syntax = true
			continue
		case rightHas:
			// 格式：}}12345
			cline = strings.TrimLeft(cline, " \t")
			cline = strings.TrimPrefix(cline, delimRight)
			syntax = false
		}

		if syntax {
			if clineTrim == "" || strings.HasPrefix(clineTrim, "//") {
				// 空行或注释行跳过
				continue
			}
			// 格式：if eq 1 1 → 自动包裹分隔符
			bytesBuffer.WriteString(delimLeft)
			bytesBuffer.WriteString(cline)
			bytesBuffer.WriteString(delimRight)
		} else {
			// 文本行
			bytesBuffer.WriteString(cline)
			if k != clinesL {
				bytesBuffer.WriteString(lineSep)
			}
		}
	}

	if bytesBuffer.Len() != 0 {
		return bytesBuffer.String()
	}
	return c
}

// templateContextKey 是 Execute 把 *TemplateExtend 注入到点对象 ctx 时使用的 key。
//
// 模板里只能传字符串，所以 key 是字符串：
//
//	{{$t := .Context.Value "Template"}}
//
// Go 侧同样用这个字符串取值（包内请用 templateFrom）：
//
//	te, _ := ctx.Value("Template").(*TemplateExtend)
const templateContextKey = "Template"

// templateFrom 取出 Execute 注入的模板扩展；没有注入时返回 nil。
//
// 未导出：外部代码用 ctx.Value("Template").(*TemplateExtend)，包内用它省掉类型断言。
func templateFrom(ctx context.Context) *TemplateExtend {
	if ctx == nil {
		return nil
	}
	te, _ := ctx.Value(templateContextKey).(*TemplateExtend)
	return te
}

// FuncArgs 是「模板函数」运行时的点（dot）。
//
// 参数用 Arg/Args/NArg 读取，返回值用 Result 写入；如果整个模板没有调用过
// Result，渲染出来的文本就是唯一的返回值。
//
//	{{define "greet"}}Hello {{.Arg 0}}{{end}}   →  f("World") 得到 ["Hello World"]
//	{{define "add"}}{{.Result (Compute (.Arg 0) "+" (.Arg 1))}}{{end}}
type FuncArgs struct {
	args  []any
	ret   []any
	wrote bool // Result 是否被调用过：调用过就以它为准，不再回退到渲染文本
}

// Arg 返回第 i 个参数（从 0 开始）。
// 越界返回错误而不是 nil，避免模板里写错序号却静默变成 <no value>。
func (T *FuncArgs) Arg(i int) (any, error) {
	if i < 0 || i >= len(T.args) {
		return nil, fmt.Errorf("arg %d out of range: the template was called with %d argument(s)", i, len(T.args))
	}
	return T.args[i], nil
}

// Args 返回全部参数。
func (T *FuncArgs) Args() []any {
	return T.args
}

// NArg 返回参数个数。
func (T *FuncArgs) NArg() int {
	return len(T.args)
}

// Result 追加返回值。
//
// 传入单个 []any 时会展开，所以 {{CallMethod . "Result" .Args}} 表示
// 「把所有参数原样当作返回值」，而不是返回一个切片。
//
// 与模板函数的 (T, error) 约定一致：**最后一个值**是 error 且非 nil 时，
// 它会成为调用错误（见 Func），而不是一个返回值。
func (T *FuncArgs) Result(out ...any) {
	T.wrote = true
	if len(out) == 1 {
		if s, ok := out[0].([]any); ok {
			out = s
		}
	}
	T.ret = append(T.ret, out...)
}

// TemplateCall 是由模板定义出来的函数，可以直接在 Go 里调用。
//
// 返回 Result 写入的值（最后一个值若是非 nil 的 error，则作为返回的 error）；
// 模板没有调用 Result 时，返回渲染出的文本。
type TemplateCall func(args ...any) ([]any, error)

// TemplateExtend 把「模板」变成「可调用的函数」。
//
// 模板引擎本身不能定义函数，这里补上：一个 {{define "name"}}...{{end}}
// 可以被包装成 Go 函数（Func）。
//
// 获取方式：模板里 {{$t := .Context.Value "Template"}}，
// Go 里包内用 templateFrom(ctx)（外部代码用 ctx.Value("Template").(*TemplateExtend)）；
// 两者都是 Execute 注入的那个句柄。
type TemplateExtend struct {
	tmpl *template.Template
}

func newTemplateExtend(t *template.Template) *TemplateExtend {
	return &TemplateExtend{tmpl: t}
}

// Defined 报告名为 name 的模板是否已定义。
func (T *TemplateExtend) Defined(name string) bool {
	return T != nil && T.tmpl != nil && T.tmpl.Lookup(name) != nil
}

// template 解析出名为 name 的模板，供后续多次调用复用（省掉每次的锁 + 查表）。
func (T *TemplateExtend) template(name string) (*template.Template, error) {
	if T == nil || T.tmpl == nil {
		return nil, errTemplateNotParse
	}
	tmpl := T.tmpl.Lookup(name)
	if tmpl == nil {
		return nil, fmt.Errorf("template %q not defined", name)
	}
	return tmpl, nil
}

// Func 把名为 name 的模板包装成可在 Go 里直接调用的函数。
//
// 模板内部用 .Arg/.Args 读参数、用 .Result 写返回值：
//   - 调用了 Result：返回它写入的值；最后一个值是 error 且非 nil 时当作调用错误；
//   - 没有调用 Result：渲染出的文本就是唯一的返回值。
//
// 模板执行出错时返回该错误，不会 panic。
//
//	f, _ := templateFrom(ctx).Func("greet")
//	out, err := f("World")   // out[0] 是渲染结果或 Result 写入的值
func (T *TemplateExtend) Func(name string) (TemplateCall, error) {
	tmpl, err := T.template(name)
	if err != nil {
		return nil, err
	}
	return func(args ...any) ([]any, error) {
		return runTemplateFunc(tmpl, args)
	}, nil
}

// runTemplateFunc 执行一个模板函数：渲染到缓冲区，优先返回 Result 写入的值，
// 没有写 Result 时返回渲染出的文本。
func runTemplateFunc(tmpl *template.Template, args []any) ([]any, error) {
	p := &FuncArgs{args: args}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, p); err != nil {
		return nil, err
	}
	if !p.wrote {
		return []any{buf.String()}, nil
	}
	// 与模板函数的 (T, error) 约定一致：最后一个值是 error 且非 nil 时就是调用错误。
	if n := len(p.ret); n > 0 {
		if err, ok := p.ret[n-1].(error); ok && err != nil {
			return nil, err
		}
	}
	return p.ret, nil
}

// Register 把名为 name 的模板注册成同名模板函数，注册之后（本次执行余下的部分、
// 以及之后解析的模板）就可以直接写 {{name .}} 调用它。
//
// 之所以能在运行期注册，是因为本包的 Template.Parse 关掉了「函数必须已定义」的
// 解析期校验（见 Template.ParseMode）：未定义的函数改成执行期报错。
//
// 返回值遵循与 Func 相同的约定：
//   - 模板没有调用 Result：渲染文本就是返回值；
//   - Result 的最后一个值是 error 且非 nil：调用出错；
//   - 一个返回值原样返回，多个返回值返回 []any，没有返回值返回 nil。
//
// 注册会覆盖同名函数（包括 TemplateFunc 里的内置函数），请谨慎使用名字。
func (T *TemplateExtend) Register(name string) error {
	call, err := T.Func(name)
	if err != nil {
		return err
	}
	T.tmpl.Funcs(template.FuncMap{name: func(args ...any) (any, error) {
		out, err := call(args...)
		if err != nil {
			return nil, err
		}
		switch len(out) {
		case 0:
			return nil, nil
		case 1:
			return out[0], nil
		}
		return out, nil
	}})
	return nil
}

// Execute 执行名为 name 的模板，把内容写入 out。
//
//	name string		模板名称
//	out io.Writer	输出目标
//	in any			模板点（会顺带注入 TemplateExtend）
func (T *TemplateExtend) Execute(name string, out io.Writer, in any) error {
	if out == nil {
		return errors.New("out writer is nil")
	}
	tmpl, err := T.template(name)
	if err != nil {
		return err
	}
	if tdot, ok := in.(vweb.DotContexter); ok {
		tdot.WithContext(context.WithValue(tdot.Context(), templateContextKey, T))
	}
	return tmpl.Execute(out, in)
}
