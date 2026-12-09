package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/456vv/vweb/v3"
)

// newExtend 解析 text 并返回对应的扩展句柄（等价于 Execute 时注入的那个）。
func newExtend(t *testing.T, text string) *TemplateExtend {
	t.Helper()
	var tp Template
	if err := tp.ParseText("t", text); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return newTemplateExtend(tp.t)
}

// Test_TemplateExtend_FuncText 校验「模板即函数」的默认语义：
// 没有调用 Result 时，渲染出的文本就是唯一的返回值。
func Test_TemplateExtend_FuncText(t *testing.T) {
	te := newExtend(t, `{{define "greet"}}Hello {{.Arg 0}}{{end}}`)
	f, err := te.Func("greet")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := f("World")
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 1 || out[0] != "Hello World" {
		t.Fatalf("out = %#v, want [\"Hello World\"]", out)
	}
}

// Test_TemplateExtend_FuncResult 校验 Result 写入的返回值优先于渲染文本。
func Test_TemplateExtend_FuncResult(t *testing.T) {
	te := newExtend(t, `{{define "f"}}ignored text{{.Result (.Arg 0) (.NArg)}}{{end}}`)
	f, err := te.Func("f")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := f("x", "y")
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 2 || out[0] != "x" || out[1] != 2 {
		t.Fatalf("out = %#v, want [x 2]", out)
	}
}

// Test_TemplateExtend_FuncCompute 校验文档里的 add 示例：
// Compute 返回 (any, error)，nil 错误被引擎丢掉，Result 只收到一个值。
func Test_TemplateExtend_FuncCompute(t *testing.T) {
	te := newExtend(t, `{{define "add"}}{{.Result (Compute (.Arg 0) "+" (.Arg 1))}}{{end}}`)
	f, err := te.Func("add")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := f(1, 2)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 1 || fmt.Sprint(out[0]) != "3" {
		t.Fatalf("out = %#v, want [3]", out)
	}
}

// Test_TemplateExtend_ResultArgs 校验 Result 对单个 []any 实参的展开。
func Test_TemplateExtend_ResultArgs(t *testing.T) {
	te := newExtend(t, `{{define "f"}}{{.Result .Args}}{{end}}`)
	f, err := te.Func("f")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := f(1, 2, 3)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 3 || out[0] != 1 || out[2] != 3 {
		t.Fatalf("out = %#v, want [1 2 3]", out)
	}
}

// Test_TemplateExtend_ResultNil 回归：Result(nil) 要能原样返回，不产生 invalid 值。
func Test_TemplateExtend_ResultNil(t *testing.T) {
	te := newExtend(t, `{{define "f"}}{{.Result (Nil)}}{{end}}`)
	f, err := te.Func("f")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := f()
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 1 || out[0] != nil {
		t.Fatalf("out = %#v, want [nil]", out)
	}
}

// Test_TemplateExtend_ArgOutOfRange 回归：越界以前是 panic / 静默 nil，现在是错误。
func Test_TemplateExtend_ArgOutOfRange(t *testing.T) {
	for _, text := range []string{
		`{{define "f"}}{{.Arg 9}}{{end}}`,
		`{{define "f"}}{{.Arg -1}}{{end}}`,
	} {
		te := newExtend(t, text)
		f, err := te.Func("f")
		if err != nil {
			t.Fatalf("Func: %v", err)
		}
		if _, err := f("only"); err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Errorf("%s: err = %v, want \"out of range\"", text, err)
		}
	}
}

// Test_TemplateExtend_Undefined 校验未定义模板的错误文案。
func Test_TemplateExtend_Undefined(t *testing.T) {
	te := newExtend(t, `{{define "f"}}x{{end}}`)
	if te.Defined("f") != true {
		t.Error("Defined(f) = false, want true")
	}
	if te.Defined("nope") != false {
		t.Error("Defined(nope) = true, want false")
	}
	if _, err := te.Func("nope"); err == nil || !strings.Contains(err.Error(), `template "nope" not defined`) {
		t.Errorf("Func(nope) err = %v", err)
	}
	if err := te.Execute("nope", &bytes.Buffer{}, nil); err == nil {
		t.Error("ExecuteTemplate(nope) = nil, want error")
	}
}

// Test_TemplateExtend_ResultError 校验「Result 的最后一个值是 error」的约定：
// 作为最后一个值 → 调用错误；不是最后一个值 → 只是一个普通值。
func Test_TemplateExtend_ResultError(t *testing.T) {
	// 借全局 TemplateFunc 造一个「把 error 当普通值返回」的函数
	// （返回值声明成 any，所以引擎不会把它当成 error 槽位）。
	old, existed := TemplateFunc["__errValue"]
	TemplateFunc["__errValue"] = func(msg string) any { return errors.New(msg) }
	defer func() {
		if existed {
			TemplateFunc["__errValue"] = old
		} else {
			delete(TemplateFunc, "__errValue")
		}
	}()

	// 最后一个值是 error → 调用错误
	te := newExtend(t, `{{define "f"}}{{.Result "v" (__errValue "boom")}}{{end}}`)
	f, err := te.Func("f")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	if _, err := f(); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v, want \"boom\"", err)
	}

	// 不是最后一个值 → 原样当作返回值
	te2 := newExtend(t, `{{define "g"}}{{.Result (__errValue "boom") "v"}}{{end}}`)
	g, err := te2.Func("g")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := g()
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("out = %#v, want 2 values", out)
	}
	if e, ok := out[0].(error); !ok || e.Error() != "boom" {
		t.Fatalf("out[0] = %#v, want the error value", out[0])
	}
}

// Test_TemplateExtend_ArgError 校验 Arg 越界的错误能从 Func 里带出来（不 panic）。
func Test_TemplateExtend_ArgError(t *testing.T) {
	te := newExtend(t, `{{define "f"}}x{{.Arg 9}}{{end}}`)
	f, err := te.Func("f")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	if _, err := f(); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Errorf("err = %v, want \"out of range\"", err)
	}
}

// Test_TemplateExtend_Register 校验运行期注册：注册之后，同一份模板余下的部分
// 就能直接按名字调用它（依赖 Parse 关掉了「函数必须已定义」的解析期校验）。
func Test_TemplateExtend_Register(t *testing.T) {
	text := `{{define "greet"}}Hi {{.Arg 0}}{{end}}` +
		`{{$t := .Context.Value "Template"}}{{$t.Register "greet"}}` +
		`{{greet "Tom"}}`
	var tp Template
	if err := tp.ParseText("t", text); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var buf bytes.Buffer
	if err := tp.Execute("", &buf, new(vweb.Dot)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got, want := buf.String(), "Hi Tom"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// Test_TemplateExtend_RegisterMulti 校验多返回值经注册后按 []any 交给模板
// （与 Func 的约定一致：一个值原样、多个值给切片、没有值给 nil）。
func Test_TemplateExtend_RegisterMulti(t *testing.T) {
	text := `{{define "pair"}}{{.Result 1 2}}{{end}}` +
		`{{define "none"}}{{.Result}}{{end}}` +
		`{{$t := .Context.Value "Template"}}{{$t.Register "pair"}}{{$t.Register "none"}}` +
		`({{pair}})({{none}})`
	var tp Template
	if err := tp.ParseText("t", text); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var buf bytes.Buffer
	if err := tp.Execute("", &buf, new(vweb.Dot)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got, want := buf.String(), "([1 2])(<no value>)"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// Test_TemplateExtend_RegisterError 校验模板函数出错时注册后的调用也会报错。
func Test_TemplateExtend_RegisterError(t *testing.T) {
	text := `{{define "bad"}}{{.Arg 3}}{{end}}` +
		`{{$t := .Context.Value "Template"}}{{$t.Register "bad"}}{{bad}}`
	var tp Template
	if err := tp.ParseText("t", text); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var buf bytes.Buffer
	err := tp.Execute("", &buf, new(vweb.Dot))
	if err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("err = %v, want \"out of range\"", err)
	}
}

// Test_TemplateExtend_RegisterUndefined 校验注册未定义模板的错误。
func Test_TemplateExtend_RegisterUndefined(t *testing.T) {
	te := newExtend(t, `{{define "f"}}x{{end}}`)
	if err := te.Register("nope"); err == nil || !strings.Contains(err.Error(), `template "nope" not defined`) {
		t.Fatalf("err = %v", err)
	}
}

// Test_Template_UndefinedFuncAtExec 说明关掉解析期校验后的行为：
// 未定义的函数在解析时放过，执行时报 "not a defined function"。
func Test_Template_UndefinedFuncAtExec(t *testing.T) {
	var tp Template
	if err := tp.ParseText("t", `{{nope 1}}`); err != nil {
		t.Fatalf("parse should succeed, got %v", err)
	}
	var buf bytes.Buffer
	err := tp.Execute("", &buf, new(vweb.Dot))
	if err == nil || !strings.Contains(err.Error(), "not a defined function") {
		t.Fatalf("err = %v, want \"not a defined function\"", err)
	}
}

// Test_TemplateExtend_ExecuteTemplate 校验直接执行子模板。
func Test_TemplateExtend_Execute(t *testing.T) {
	te := newExtend(t, `{{define "f"}}dot={{.Name}}{{end}}`)
	var buf bytes.Buffer
	if err := te.Execute("f", &buf, map[string]string{"Name": "v"}); err != nil {
		t.Fatalf("ExecuteTemplate: %v", err)
	}
	if got, want := buf.String(), "dot=v"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// Test_templateFrom 校验 Execute 注入的句柄能从点的 ctx 里取回来（包内便利函数）。
func Test_templateFrom(t *testing.T) {
	if templateFrom(nil) != nil {
		t.Error("templateFrom(nil) != nil")
	}
	if templateFrom(context.Background()) != nil {
		t.Error("templateFrom(空 ctx) != nil")
	}

	var tp Template
	if err := tp.ParseText("t", `{{define "greet"}}Hi {{.Arg 0}}{{end}}`); err != nil {
		t.Fatalf("parse: %v", err)
	}
	dot := new(vweb.Dot)
	var buf bytes.Buffer
	if err := tp.Execute("", &buf, dot); err != nil {
		t.Fatalf("execute: %v", err)
	}

	te := templateFrom(dot.Context())
	if te == nil {
		t.Fatal("点的 ctx 里没有注入 *TemplateExtend")
	}
	if !te.Defined("greet") {
		t.Error(`Defined("greet") = false，注入的句柄不对`)
	}
	f, err := te.Func("greet")
	if err != nil {
		t.Fatalf("Func: %v", err)
	}
	out, err := f("Tom")
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(out) != 1 || out[0] != "Hi Tom" {
		t.Fatalf("out = %#v, want [\"Hi Tom\"]", out)
	}
}

// Test_TemplateExtend_FuncFromTemplate 校验模板里拿到扩展句柄并调用它
// （.Context.Value "Template" 这条路径，key 必须保持字符串 "Template"）。
func Test_TemplateExtend_FuncFromTemplate(t *testing.T) {
	var tp Template
	// 函数值在模板里要用 call 调用；Func 的第二个返回值是 error，
	// 出错时引擎会直接中止，所以这里只接第一个返回值。
	text := `{{define "greet"}}Hi {{.Arg 0}}{{end}}` +
		`{{$t := .Context.Value "Template"}}{{$f := $t.Func "greet"}}{{$out := call $f "Tom"}}{{index $out 0}}`
	if err := tp.ParseText("t", text); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := tp.Execute("", &buf, new(vweb.Dot)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got, want := buf.String(), "Hi Tom"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}
