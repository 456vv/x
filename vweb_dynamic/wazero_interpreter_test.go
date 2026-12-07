package vweb_dynamic

import (
	"bytes"
	"testing"
)

// Test_wazero_Interpreter 覆盖解释器引擎开关（与 Wazy.Interpreter 对称）。
func Test_wazero_Interpreter(t *testing.T) {
	var w Wazero
	w.Interpreter = true
	w.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := w.ParseFile(wazyTestWasm); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("add", &out, uint32(2), uint32(3)); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// Test_wazeroClosedModuleError 覆盖 _start 里 proc_exit(0) 后的明确报错：
// 模块已被关闭时，不应再抛出 "模块未导出任何可识别的内存管理函数"。
func Test_wazeroClosedModuleError(t *testing.T) {
	// startExitWasm 的 _start 调 proc_exit(0)，模块随即被关闭。
	var w Wazero
	if err := w.ParseText("exit.wasm", string(startExitWasm)); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	err := w.Execute("Main", &out)
	if err == nil {
		t.Fatal("want error for module closed by proc_exit")
	}
	if !bytes.Contains([]byte(err.Error()), []byte("module closed by proc_exit")) {
		t.Fatalf("error = %v, want mention of module closed by proc_exit", err)
	}
}

// Test_wazyClosedModuleError 同上，wazy 后端。
func Test_wazyClosedModuleError(t *testing.T) {
	var w Wazy
	if err := w.ParseText("exit.wasm", string(startExitWasm)); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	err := w.Execute("Main", &out)
	if err == nil {
		t.Fatal("want error for module closed by proc_exit")
	}
	if !bytes.Contains([]byte(err.Error()), []byte("module closed by proc_exit")) {
		t.Fatalf("error = %v, want mention of module closed by proc_exit", err)
	}
}
