package vweb_dynamic

import (
	"bytes"
	"testing"
)

// wasiP2Modules 是 wasip2.Host 应注册的代表性模块名（接口 × 版本）。
// 版本 0.2.0 ~ 0.2.7 都会注册，这里只取首尾两版做抽样。
var wasiP2Modules = []string{
	"wasi:io/error@0.2.0",
	"wasi:io/poll@0.2.7",
	"wasi:io/streams@0.2.0",
	"wasi:clocks/monotonic-clock@0.2.0",
	"wasi:clocks/wall-clock@0.2.7",
	"wasi:random/random@0.2.0",
	"wasi:random/insecure@0.2.0",
	"wasi:random/insecure-seed@0.2.7",
	"wasi:filesystem/types@0.2.0",
	"wasi:filesystem/preopens@0.2.7",
	"wasi:sockets/network@0.2.0",
	"wasi:sockets/instance-network@0.2.0",
	"wasi:sockets/tcp@0.2.7",
	"wasi:sockets/tcp-create-socket@0.2.0",
	"wasi:sockets/udp@0.2.0",
	"wasi:sockets/udp-create-socket@0.2.7",
	"wasi:sockets/ip-name-lookup@0.2.0",
	"wasi:tls/types@0.2.0-draft",
	"wasi:http/types@0.2.0",
	"wasi:http/incoming-handler@0.2.7",
	"wasi:http/outgoing-handler@0.2.0",
}

// Test_wasip2ModulesRegistered 校验两条后端都把 wasi:*@0.2.x 的 core 模块
// 注册进了 Runtime（移植 internal/wazero/wasip2 后，Wazy 必须与 Wazero 一致）。
//
// 这只验证「接线」，不验证各函数行为；真实 guest 的 e2e 需要 TinyGo 产物。
func Test_wasip2ModulesRegistered(t *testing.T) {
	t.Run("wazero", func(t *testing.T) {
		var w Wazero
		if err := w.ParseFile(wazyTestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		for _, name := range wasiP2Modules {
			if m := w.runtime.Module(name); m == nil {
				t.Errorf("wazero: wasip2 module %q not registered", name)
			}
		}
	})

	t.Run("wazy", func(t *testing.T) {
		var w Wazy
		if err := w.ParseFile(wazyTestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		for _, name := range wasiP2Modules {
			if m := w.runtime.Module(name); m == nil {
				t.Errorf("wazy: wasip2 module %q not registered", name)
			}
		}
	})
}

// Test_wazy_wasip2Preopen 覆盖 rootPath 非空时把宿主目录登记为
// wasi:filesystem/preopens 的预打开目录（两侧行为一致：不应报错）。
func Test_wazy_wasip2Preopen(t *testing.T) {
	var w Wazy
	w.SetPath("testdata/wwwroot/", "wazero/add.wasm")
	if err := w.ParseFile(wazyTestWasm); err != nil {
		t.Fatalf("parse: %v", err)
	}
	defer w.Close()

	var out bytes.Buffer
	if err := w.Execute("add", &out, uint32(1), uint32(2)); err != nil {
		t.Fatalf("execute: %v", err)
	}
}

// Test_wazy_ReParseClosesHost 覆盖可重入：重复 parse 时旧的 wasip2.Host
// 必须被 closeLocked 关闭（否则 filesystem/http 管理器资源会泄漏）。
func Test_wazy_ReParseClosesHost(t *testing.T) {
	var w Wazy
	if err := w.ParseFile(wazyTestWasm); err != nil {
		t.Fatalf("parse #1: %v", err)
	}
	first := w.host
	if first == nil {
		t.Fatal("host is nil after parse")
	}
	if err := w.ParseFile(wazyTestWasm); err != nil {
		t.Fatalf("parse #2: %v", err)
	}
	if w.host == first {
		t.Fatal("host was not recreated on re-parse")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if w.host != nil {
		t.Fatal("host should be nil after Close")
	}
}
