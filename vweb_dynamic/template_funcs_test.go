package vweb_dynamic

import (
	"bytes"
	"strings"
	"testing"
)

// Test_Template_FuncMapFiltered 回归：默认 TemplateFunc 里有签名不被
// text/template 接受的函数（Recv/TrySend/TryRecv 的第二个返回值是 bool，
// Register/Set/Delete/Panic 是 0 返回值）。整表注入会让 Parse 直接 panic，
// 所以 Template 引擎会过滤掉这些函数。
func Test_Template_FuncMapFiltered(t *testing.T) {
	var tp Template
	if err := tp.ParseText("t", "len={{Len .}}"); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var out bytes.Buffer
	if err := tp.Execute("", &out, 1, 2, 3); err != nil {
		t.Fatalf("execute: %v", err)
	}
	// Len 收到的是 []any{1,2,3}（Execute 的可变参数整体作为模板点）
	if got, want := out.String(), "len=3"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// Test_Template_SkipsInvalidFuncs 校验被过滤的函数在模板里是"未定义"。
// 只有签名不被 text/template 接受的才被过滤：
//   - Recv 第二个返回值是 bool；
//   - Register / Delete 是 0 返回值。
//
// 像 TrySend/Set（1 个返回值）仍然是可用的。
func Test_Template_SkipsInvalidFuncs(t *testing.T) {
	for _, name := range []string{"Recv", "Register", "Delete"} {
		var tp Template
		err := tp.ParseText("t", "{{"+name+" .}}")
		if err == nil || !strings.Contains(err.Error(), "not defined") {
			t.Errorf("%s: err = %v, want \"not defined\"", name, err)
		}
	}
}

// Test_Template_DotIsArgs 说明模板点形状：Execute 的可变参数整体作为点，
// 取第一个参数要用 {{index . 0}}。
func Test_Template_DotIsArgs(t *testing.T) {
	var tp Template
	if err := tp.ParseText("t", `first={{index . 0}}`); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var out bytes.Buffer
	if err := tp.Execute("", &out, "hello", "Welcome"); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got, want := out.String(), "first=hello"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}
