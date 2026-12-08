package vweb_dynamic

import (
	"bytes"
	"os"
	"testing"
)

// tinyGoGuestWasm 是用 TinyGo 真实构建的 guest（源码见
// testdata/wwwroot/wazy/general.go）。构建命令：
//
//	set WASMOPT=I:\Goo\binaryen\bin\wasm-opt.exe
//	tinygo build -no-debug -o testdata/wwwroot/wazy/render.wasm \
//	    -target=wasip1 -buildmode=c-shared testdata/wwwroot/wazy/general.go
//
// 说明：
//   - 走 wasip1 + c-shared（wasip2 需要 wasm-tools 做 component 包装）；
//     它导出 _initialize（所以会走 ExecuteContext 的 component 风格初始化路径），
//     不导出 _start。
//   - 导入只有 wasi_snapshot_preview1.* 与 env.tf_*，asyncify 已被 wasm-opt 内联。
//
// 文件缺失时测试自动跳过（仓库不含该二进制也能跑全量测试）。
const tinyGoGuestWasm = "testdata/wwwroot/wazy/render.wasm"

// tinyGoPage 是传给 guest 的 root 对象。
// 字段名必须与 guest 里 tf_root_get_path / tf_root_set_path 的路径一致：
// Title / Items / Meta.lang / Tags.0。
type tinyGoPage struct {
	Title string         `json:"title"`
	Items []int          `json:"items"`
	Meta  map[string]any `json:"meta"`
	Tags  []string       `json:"tags"`
}

// SetTitle 供 guest 的 tf_root_call(root, "SetTitle", "...") 调用（必须指针接收者）。
func (p *tinyGoPage) SetTitle(s string) { p.Title = s }

func tinyGoGuestAvailable(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(tinyGoGuestWasm); err != nil {
		t.Skipf("%s 不存在（需要 TinyGo + Binaryen 构建），跳过真实 guest e2e", tinyGoGuestWasm)
	}
}

// Test_realGuest_TinyGo 在真实 TinyGo 产物上端到端验证两条后端：
//   - 有 root：guest 走 tf_root_handle/tf_root_get_path/tf_root_len +
//     tf_root_set_path + tf_root_call，并把渲染好的 HTML 作为 body 返回；
//   - 无 root：guest 退化为调 TemplateFunc["Get"]；
//   - 扁平参数：Execute("Echo", out, nil, []byte("hi"))。
func Test_realGuest_TinyGo(t *testing.T) {
	tinyGoGuestAvailable(t)

	old, existed := TemplateFunc["Get"]
	TemplateFunc["Get"] = func(key string) any {
		if key == "Title" {
			return "no-root-title"
		}
		return nil
	}
	defer func() {
		if existed {
			TemplateFunc["Get"] = old
			return
		}
		delete(TemplateFunc, "Get")
	}()

	// 三条用例在两条后端上跑同一份 wasm，body 必须完全一致。
	type run func(t *testing.T, root *tinyGoPage, out *bytes.Buffer) error

	backends := map[string]func(t *testing.T) run{
		"wazero": func(t *testing.T) run {
			w := &Wazero{RootAsFirstArg: true}
			w.SetPath("testdata/wwwroot/", tinyGoGuestWasm)
			if err := w.ParseFile(tinyGoGuestWasm); err != nil {
				t.Fatalf("parse: %v", err)
			}
			t.Cleanup(func() { _ = w.Close() })
			return func(t *testing.T, root *tinyGoPage, out *bytes.Buffer) error {
				if root == nil {
					return w.Execute("Main", out)
				}
				return w.Execute("Main", out, root)
			}
		},
		"wazy": func(t *testing.T) run {
			w := &Wazy{RootAsFirstArg: true}
			w.SetPath("testdata/wwwroot/", tinyGoGuestWasm)
			if err := w.ParseFile(tinyGoGuestWasm); err != nil {
				t.Fatalf("parse: %v", err)
			}
			t.Cleanup(func() { _ = w.Close() })
			return func(t *testing.T, root *tinyGoPage, out *bytes.Buffer) error {
				if root == nil {
					return w.Execute("Main", out)
				}
				return w.Execute("Main", out, root)
			}
		},
	}

	bodies := map[string]map[string]string{}

	for name, mk := range backends {
		name, mk := name, mk
		t.Run(name, func(t *testing.T) {
			exec := mk(t)
			bodies[name] = map[string]string{}

			// --- 有 root：字体渲染 + 就地改字段 + 调方法 ---
			root := &tinyGoPage{
				Title: "<Hello>",
				Items: []int{1, 2, 3},
				Meta:  map[string]any{"lang": "en"},
				Tags:  []string{"a", "b"},
			}
			var out bytes.Buffer
			if err := exec(t, root, &out); err != nil {
				t.Fatalf("execute Main(root): %v", err)
			}
			bodies[name]["root"] = out.String()

			if want := "<h1><Hello></h1><p>items: 3</p>"; out.String() != want {
				t.Fatalf("body = %q, want %q", out.String(), want)
			}
			// guest 侧的 tf_root_set_path / tf_root_call 应当真的改到宿主对象
			if root.Title != "from-wazy" {
				t.Errorf("root.Title = %q, want from-wazy (tf_root_call)", root.Title)
			}
			if got := root.Meta["lang"]; got != "zh-CN" {
				t.Errorf("root.Meta[lang] = %v, want zh-CN (tf_root_set_path)", got)
			}
			if len(root.Tags) == 0 || root.Tags[0] != "first" {
				t.Errorf("root.Tags = %v, want [first ...] (tf_root_set_path)", root.Tags)
			}

			// --- 无 root：走 TemplateFunc["Get"] 兜底路径 ---
			out.Reset()
			if err := exec(t, nil, &out); err != nil {
				t.Fatalf("execute Main(no root): %v", err)
			}
			bodies[name]["nort"] = out.String()
			if want := "<h1>no-root-title</h1>"; out.String() != want {
				t.Fatalf("body = %q, want %q", out.String(), want)
			}
		})
	}

	// 两条后端的 body 必须逐字节一致
	if len(bodies) == 2 {
		for k, v := range bodies["wazero"] {
			if got := bodies["wazy"][k]; got != v {
				t.Errorf("body[%s] mismatch: wazero=%q wazy=%q", k, v, got)
			}
		}
	}
}

// Test_realGuest_TinyGoFlatArgs 覆盖扁平参数入口（Echo(ptr,len)），
// 使用默认 RootAsFirstArg=false（[]byte 直接作为入口参数）。
func Test_realGuest_TinyGoFlatArgs(t *testing.T) {
	tinyGoGuestAvailable(t)

	const want = "echo: hi"

	t.Run("wazero", func(t *testing.T) {
		var w Wazero
		w.SetPath("testdata/wwwroot/", tinyGoGuestWasm)
		if err := w.ParseFile(tinyGoGuestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("Echo", &out, []byte("hi")); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != want {
			t.Fatalf("body = %q, want %q", out.String(), want)
		}
	})

	t.Run("wazy", func(t *testing.T) {
		var w Wazy
		w.SetPath("testdata/wwwroot/", tinyGoGuestWasm)
		if err := w.ParseFile(tinyGoGuestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("Echo", &out, []byte("hi")); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != want {
			t.Fatalf("body = %q, want %q", out.String(), want)
		}
	})
}

// Test_realGuest_TinyGoBatch 覆盖**批量取数**入口（MainBatch）：
// guest 里用 tf_root_i64 一次拿到 Items，再拼成 <ul>。
// 这份 wasm 由 testdata/wwwroot/wazy/general.go 编译（render.wasm），
// 所以它同时验证了「参考示例里的批量写法」在两个后端上都能跑。
func Test_realGuest_TinyGoBatch(t *testing.T) {
	tinyGoGuestAvailable(t)

	root := &tinyGoPage{Title: "T", Items: []int{1, 2, 3}}
	const want = "<h1>T</h1><ul><li>1</li><li>2</li><li>3</li></ul>"

	t.Run("wazero", func(t *testing.T) {
		w := &Wazero{RootAsFirstArg: true}
		w.SetPath("testdata/wwwroot/", tinyGoGuestWasm)
		if err := w.ParseFile(tinyGoGuestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("MainBatch", &out, root); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != want {
			t.Fatalf("body = %q, want %q", out.String(), want)
		}
	})

	t.Run("wazy", func(t *testing.T) {
		w := &Wazy{RootAsFirstArg: true}
		w.SetPath("testdata/wwwroot/", tinyGoGuestWasm)
		if err := w.ParseFile(tinyGoGuestWasm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		defer w.Close()

		var out bytes.Buffer
		if err := w.Execute("MainBatch", &out, root); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if out.String() != want {
			t.Fatalf("body = %q, want %q", out.String(), want)
		}
	})
}
