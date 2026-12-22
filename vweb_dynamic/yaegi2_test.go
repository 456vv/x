package vweb_dynamic

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// copyTree 把 src 目录复制到 dst（测试用：避免把生成物写进 testdata）。
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o777)
		}
		contact, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, contact, 0o666)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// yaegi2TestRoot 复制 testdata/wwwroot 的 yagei 页面与 src 依赖到临时 GOPATH。
func yaegi2TestRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	copyTree(t, filepath.Join("testdata", "wwwroot", "yagei"), filepath.Join(root, "yagei"))
	copyTree(t, filepath.Join("testdata", "wwwroot", "src"), filepath.Join(root, "src"))
	return root
}

// Test_Yaegi2 与 Test_Yaegi 相同的页面：标头 entryName、额外文件（file=）、
// 模板函数包（import "this"）、GOPATH 内的第三方包、并发 Execute。
func Test_Yaegi2(t *testing.T) {
	root := yaegi2TestRoot(t)

	yaegi := &Yaegi2{}
	defer yaegi.Close()
	yaegi.SetPath(root, "yagei/y1.go")

	if err := yaegi.ParseFile(filepath.Join(yaegi.rootPath, yaegi.pagePath)); err != nil {
		t.Fatal(err)
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := range 100 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			buf := bytes.NewBuffer(nil)
			if err := yaegi.Execute("", buf, i); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
				return
			}
			if got, want := buf.String(), fmt.Sprint(i); got != want {
				mu.Lock()
				errs = append(errs, fmt.Errorf("got %q, want %q", got, want))
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		t.Error(err)
	}
}

func Test_Yaegi2_1(t *testing.T) {
	root := yaegi2TestRoot(t)

	yaegi := &Yaegi2{}
	defer yaegi.Close()
	yaegi.SetPath(root, "yagei/2.go")

	if err := yaegi.ParseFile(filepath.Join(yaegi.rootPath, yaegi.pagePath)); err != nil {
		t.Fatal(err)
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "xxxx"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_ParseText 内存页面：标头 entryName、模板函数、返回 (string, error)。
func Test_Yaegi2_ParseText(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	const src = `// entryName=Hello
package main

import (
	"fmt"
	"this"
)

func Hello(v interface{}) (string, error) {
	if this.IsNil(v) {
		return "", fmt.Errorf("nil value")
	}
	return fmt.Sprint("hello ", v), nil
}
`
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf, "world"); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello world"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// 返回 (string, error)：error 非 nil 时直接返回 error
	buf.Reset()
	if err := yaegi.Execute("", buf, nil); err == nil {
		t.Error("want error, got nil")
	} else if buf.Len() != 0 {
		t.Errorf("want empty output, got %q", buf.String())
	}
}

// Test_Yaegi2_EntryNames 入口名规整（entryname）与无返回值、无参数入口。
func Test_Yaegi2_EntryNames(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	const src = `package main

func Main() {}

func Empty() string { return "empty" }

func Data() []byte { return []byte("data") }
`
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	// 空入口名 -> "Main"（无返回值）
	if err := yaegi.Execute("", io.Discard); err != nil {
		t.Fatalf("Main: %v", err)
	}
	// 带扩展名的入口名 -> 去掉扩展名后的函数名
	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("Empty.go", buf); err != nil {
		t.Fatalf("Empty: %v", err)
	}
	if got, want := buf.String(), "empty"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// 返回 []byte
	buf.Reset()
	if err := yaegi.Execute("Data.go", buf); err != nil {
		t.Fatalf("Data: %v", err)
	}
	if got, want := buf.String(), "data"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// 不存在的入口
	if err := yaegi.Execute("Missing.go", io.Discard); err == nil {
		t.Error("want error, got nil")
	}
}

// Test_Yaegi2_EntryWrapper 标头指定非导出入口函数：生成导出包装，
// 覆盖多参数与空白标识符参数（包装里必须改名才能转发）。
func Test_Yaegi2_EntryWrapper(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	const src = `// entryName=lower
package main

import "fmt"

func lower(a, b int, _ string) string { return fmt.Sprint(a + b) }
`
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf, 1, 2, "x"); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "3"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Reparse 再次 Parse 替换快照，旧快照的执行不受影响。
func Test_Yaegi2_Reparse(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	page := func(v string) string {
		return `// entryName=Main
package main

func Main() string { return "` + v + `" }
`
	}
	if err := yaegi.ParseText("page.go", page("one")); err != nil {
		t.Fatal(err)
	}
	if err := yaegi.ParseText("page.go", page("two")); err != nil {
		t.Fatal(err)
	}
	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "two"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Close 之后不再可用
	if err := yaegi.Close(); err != nil {
		t.Fatal(err)
	}
	if err := yaegi.Execute("", buf); !errors.Is(err, errTemplateNotParse) {
		t.Errorf("got %v, want %v", err, errTemplateNotParse)
	}
}

// Test_Yaegi2_NotParse 未解析时 Execute 返回 errTemplateNotParse。
func Test_Yaegi2_NotParse(t *testing.T) {
	yaegi := &Yaegi2{}
	if err := yaegi.Execute("Main", io.Discard, 1); !errors.Is(err, errTemplateNotParse) {
		t.Errorf("got %v, want %v", err, errTemplateNotParse)
	}
}

// Test_Yaegi2_BadSource 语法错误时 Parse 返回错误，且不破坏旧快照。
func Test_Yaegi2_BadSource(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	if err := yaegi.ParseText("page.go", "// entryName=Main\npackage main\n\nfunc Main() string { return \"ok\" }\n"); err != nil {
		t.Fatal(err)
	}
	if err := yaegi.ParseText("page.go", "package main\n\nfunc Main( {\n"); err == nil {
		t.Fatal("want error, got nil")
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "ok"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// yaegi2TestDot 模拟 vweb 的 Dot 对象：页面通过 this.CallMethod 调用它的方法。
type yaegi2TestDot struct {
	Name string
}

func (d *yaegi2TestDot) Hello() string { return "hello " + d.Name }

// Test_Yaegi2_NativeArg 页面接收宿主对象（interface{} 参数）并调用其方法，
// 与 vweb 把 Dot 交给页面的用法一致。
func Test_Yaegi2_NativeArg(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	const src = `// entryName=Main
package main

import (
	"fmt"
	"this"
)

func Main(d interface{}) (string, error) {
	v, err := this.CallMethod(d, "Hello")
	if err != nil {
		return "", err
	}
	return fmt.Sprint(v[0]), nil
}
`
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf, &yaegi2TestDot{Name: "vweb"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello vweb"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Capabilities 与 v1 相同的标准库能力：
// 真实环境变量、unsafe、syscall、os/exec（RealProcess）。
func Test_Yaegi2_Capabilities(t *testing.T) {
	yaegi := &Yaegi2{}
	defer yaegi.Close()

	const src = `// entryName=Main
package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

func Main() string {
	return fmt.Sprint(os.Getenv("VWEB_DYNAMIC_YAEGI2_TEST"), " ", unsafe.Sizeof(int(0)) > 0, " ", syscall.Getpid() > 0)
}
`
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VWEB_DYNAMIC_YAEGI2_TEST", "env-ok")

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "env-ok true true"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
