package vweb_dynamic

import (
	"bytes"
	"strings"
	"testing"
)

// Test_Template_FuncMapFiltered 回归：默认 TemplateFunc 整表注入后，普通函数照常工作。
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

// Test_Template_FuncSignatures 校验函数签名不再被过滤：0 返回值的函数
// （Register / Delete / Send / Close …）可以直接调用，(T, bool) 形态
// （Recv / TryRecv / TrySend）可以用多变量接收。
func Test_Template_FuncSignatures(t *testing.T) {
	t.Run("0 返回值", func(t *testing.T) {
		var tp Template
		if err := tp.ParseText("t", `a{{Delete . "k"}}b`); err != nil {
			t.Fatalf("parse: %v", err)
		}
		m := map[string]int{"k": 1, "v": 2}
		var out bytes.Buffer
		if err := tp.Execute("", &out, m); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if got, want := out.String(), "ab"; got != want {
			t.Errorf("body = %q, want %q", got, want)
		}
		if _, ok := m["k"]; ok {
			t.Errorf("Delete 未生效，map 仍有键 k：%v", m)
		}
	})

	t.Run("多返回值", func(t *testing.T) {
		ch := make(chan int, 1)
		ch <- 7
		close(ch)
		var tp Template
		if err := tp.ParseText("t", `{{$v, $ok := Recv .}}{{$v}}/{{$ok}}`); err != nil {
			t.Fatalf("parse: %v", err)
		}
		var out bytes.Buffer
		if err := tp.Execute("", &out, ch); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if got, want := out.String(), "7/true"; got != want {
			t.Errorf("body = %q, want %q", got, want)
		}
	})

	t.Run("多返回值单变量是错误", func(t *testing.T) {
		// 通道里先放值再关闭，避免 Recv 阻塞。
		ch := make(chan int, 1)
		ch <- 1
		close(ch)
		var tp Template
		if err := tp.ParseText("t", `{{Recv .}}`); err != nil {
			t.Fatalf("parse: %v", err)
		}
		var out bytes.Buffer
		err := tp.Execute("", &out, ch)
		if err == nil || !strings.Contains(err.Error(), "multiple-value") {
			t.Errorf("err = %v, want \"multiple-value\"", err)
		}
	})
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
