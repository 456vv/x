package vweb_dynamic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/traefik/yaegi/v2/vm"
)

// Test_Yaegi2_Host 安全模式：模板函数包（import "this"）、原生实参、
// 入口包装、标准库都能用；页面拿到的是自己的环境变量副本。
func Test_Yaegi2_Host(t *testing.T) {
	t.Setenv("VWEB_DYNAMIC_YAEGI2_HOST", "host-env")

	const src = `// entryName=lower
package main

import (
	"fmt"
	"os"
	"this"
)

func lower(d interface{}) (string, error) {
	v, err := this.CallMethod(d, "Hello")
	if err != nil {
		return "", err
	}
	return fmt.Sprint(v[0], "/", os.Getenv("VWEB_DYNAMIC_YAEGI2_HOST")), nil
}
`

	// 默认（零值）：一个环境变量也不给
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}
	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("", buf, &yaegi2TestDot{Name: "vweb"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello vweb/"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Env 显式传入宿主环境：与 v1 一致
	yaegi2 := &Yaegi2{Host: &Yaegi2Host{Env: Yaegi2HostEnv()}}
	defer yaegi2.Close()
	if err := yaegi2.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := yaegi2.Execute("", buf, &yaegi2TestDot{Name: "vweb"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello vweb/host-env"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// 只放行前缀：别的变量依旧看不到
	yaegi3 := &Yaegi2{Host: &Yaegi2Host{Env: Yaegi2EnvFilter(nil, []string{"VWEB_DYNAMIC_YAEGI2_"})}}
	defer yaegi3.Close()
	if err := yaegi3.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := yaegi3.Execute("", buf, &yaegi2TestDot{Name: "vweb"}); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "hello vweb/host-env"; got != want {
		t.Errorf("EnvFilter: got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Host_UseUnsafe 安全模式拒绝 unsafe/syscall，UseUnsafe 打开后才允许。
func Test_Yaegi2_Host_UseUnsafe(t *testing.T) {
	const src = `package main

import (
	"fmt"
	"syscall"
)

func Main() string { return fmt.Sprint(syscall.Getpid() > 0) }
`

	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	err := yaegi.ParseText("page.go", src)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	var impErr *vm.ImportError
	if !errors.As(err, &impErr) {
		t.Fatalf("got %T(%v), want *vm.ImportError", err, err)
	}
	if !impErr.NeedsUnsafe || impErr.Path != "syscall" {
		t.Errorf("got %+v, want NeedsUnsafe syscall", impErr)
	}

	// UseUnsafe：syscall 的只读子集可用
	yaegi2 := &Yaegi2{Host: &Yaegi2Host{UseUnsafe: true}}
	defer yaegi2.Close()
	if err := yaegi2.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}
	buf := bytes.NewBuffer(nil)
	if err := yaegi2.Execute("Main", buf); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "true"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Host_Budget 死循环被 Budget 上限结束，而不是拖死宿主。
// 顺带覆盖 Options 钩子：在这里收紧 Yaegi2HostOptions 的默认上限。
func Test_Yaegi2_Host_Budget(t *testing.T) {
	const src = `package main

func Main() string {
	for {
	}
	return ""
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{
		Options: func(opts *vm.Options) { opts.Budget = 1_000_000 },
	}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	err := yaegi.Execute("Main", bytes.NewBuffer(nil))
	if !errors.Is(err, vm.ErrBudget) {
		t.Fatalf("got %v, want %v", err, vm.ErrBudget)
	}
}

// Test_Yaegi2_Host_Check 安全模式的选项仍要过 Yaegi2CheckOptions：
// Options 钩子打开 Unrestricted 时 Parse 失败，而不是悄悄运行不受限的页面。
func Test_Yaegi2_Host_Check(t *testing.T) {
	yaegi := &Yaegi2{Host: &Yaegi2Host{
		Options: func(opts *vm.Options) { opts.Unrestricted = true },
	}}
	defer yaegi.Close()

	err := yaegi.ParseText("page.go", "package main\n\nfunc Main() {}\n")
	if err == nil {
		t.Fatal("want error, got nil")
	}
	var checkErr *Yaegi2CheckError
	if !errors.As(err, &checkErr) {
		t.Fatalf("got %T(%v), want *Yaegi2CheckError", err, err)
	}
	if !strings.Contains(checkErr.Error(), "Unrestricted") {
		t.Errorf("got %q, want a problem about Unrestricted", checkErr.Error())
	}
}

// Test_Yaegi2_CheckOptions 检查器本身：安全默认值通过，坏选项逐条被拒绝。
func Test_Yaegi2_CheckOptions(t *testing.T) {
	if err := Yaegi2CheckOptions(Yaegi2HostOptions()); err != nil {
		t.Fatalf("Yaegi2HostOptions() 应当通过检查：%v", err)
	}
	for name, mut := range map[string]func(*vm.Options){
		"Unrestricted": func(o *vm.Options) { o.Unrestricted = true },
		"RealProcess":  func(o *vm.Options) { o.RealProcess = true },
		"Exec":         func(o *vm.Options) { o.Exec = vm.ExecReal },
		"Budget":       func(o *vm.Options) { o.Budget = 0 },
		"BudgetRate":   func(o *vm.Options) { o.BudgetRate = 0 },
		"MaxMemory":    func(o *vm.Options) { o.MaxMemory = 0 },
		"MaxStack":     func(o *vm.Options) { o.MaxStack = -1 },
		"LoadTimeout":  func(o *vm.Options) { o.LoadTimeout = 0 },
		"Env":          func(o *vm.Options) { o.Env = nil },
		"PanicOnFatal": func(o *vm.Options) { o.PanicOnFatal = false },
		"GoList":       func(o *vm.Options) { o.GoList = true },
		"AllowStale":   func(o *vm.Options) { o.AllowStaleAOT = true },
		"NoPreflight":  func(o *vm.Options) { o.NoPreflight = true },
	} {
		opts := Yaegi2HostOptions()
		mut(&opts)
		var checkErr *Yaegi2CheckError
		if err := Yaegi2CheckOptions(opts); !errors.As(err, &checkErr) {
			t.Errorf("%s: got %v, want *Yaegi2CheckError", name, err)
		}
	}
}

// Test_Yaegi2_Host_AOT 安全模式的 AOT 副本：能看见页面类型的方法
// （fmt.Stringer、encoding/json），并且同一插件可并发 Execute。
//
// 副本必须编译进宿主（本包不带 aot/all）：没有副本时这条测试跳过，
// 由 Test_Yaegi2_Host_NativeStdlib 覆盖"真实标准库"的行为。
func Test_Yaegi2_Host_AOT(t *testing.T) {
	if len(vm.AOTPackages()) == 0 {
		t.Skip("宿主没有注册 AOT 副本（本包默认不带 aot/all）：AOT 行为无处可测")
	}

	const src = `// entryName=Main
package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

type page struct{ Name string }

func (p page) String() string { return "P:" + p.Name }

func Main(n int) (string, error) {
	b, err := json.Marshal(struct{ Name string }{Name: strings.ToUpper("vweb")})
	if err != nil {
		return "", err
	}
	return fmt.Sprint(page{Name: fmt.Sprint(n)}, " ", string(b)), nil
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := range 20 {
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
			if got, want := buf.String(), fmt.Sprintf("P:%d {\"Name\":\"VWEB\"}", i); got != want {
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

// Test_Yaegi2_Host_NativeStdlib 没有 AOT 副本时的安全模式：标准库是真实实现，
// 但接口包装器（vm.RegisterWrapper，stdsyms 生成）仍在——页面类型实现的
// fmt.Stringer、json.Marshaler 之类照旧被调用。
func Test_Yaegi2_Host_NativeStdlib(t *testing.T) {
	if len(vm.AOTPackages()) != 0 {
		t.Skip("宿主注册了 AOT 副本：本测试说的是没有副本时的行为")
	}

	const src = `// entryName=Main
package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

type page struct{ Name string }

func (p page) String() string { return "P:" + p.Name }
func (p page) MarshalJSON() ([]byte, error) { return []byte("\"custom\""), nil }

func Main(n int) (string, error) {
	b, err := json.Marshal(page{Name: strings.ToUpper("vweb")})
	if err != nil {
		return "", err
	}
	return fmt.Sprint(page{Name: fmt.Sprint(n)}, " ", string(b)), nil
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := range 20 {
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
			if got, want := buf.String(), fmt.Sprintf("P:%d \"custom\"", i); got != want {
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

// Test_Yaegi2_Host_NativeStdlibReflect 没有 AOT 副本时，靠反射找方法的库
// （text/template 的 {{.Method}}）看不到页面的方法：native 包拿到的是页面值的
// 原生副本，没有方法集。这正是 yaegi v2 的 host.Check 要求 AOT 的原因，也是
// 不带 aot/all（省下约 14MB）真正的代价。
func Test_Yaegi2_Host_NativeStdlibReflect(t *testing.T) {
	if len(vm.AOTPackages()) != 0 {
		t.Skip("宿主注册了 AOT 副本：本测试说的是没有副本时的行为")
	}

	const src = `// entryName=Main
package main

import (
	"strings"
	"text/template"
)

type page struct{ Name string }

func (p page) Upper() string { return strings.ToUpper(p.Name) }

func Main() (string, error) {
	t, err := template.New("x").Parse("{{.Upper}}")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = t.Execute(&b, page{Name: "vweb"})
	return b.String(), err
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	buf := bytes.NewBuffer(nil)
	err := yaegi.Execute("Main", buf)
	if err == nil || !strings.Contains(err.Error(), "can't evaluate field Upper") {
		t.Fatalf("got out=%q err=%v, want text/template to fail on the page method (an AOT copy of text/template would find it)", buf.String(), err)
	}
}

// Test_Yaegi2_Host_Cancel 安全模式下 ExecuteContext 的 ctx 结束会中断页面执行
// （Options 打开 Cancel），用于客户端断开时放弃一次渲染。
func Test_Yaegi2_Host_Cancel(t *testing.T) {
	const src = `package main

import "time"

func Main() string {
	for {
		time.Sleep(time.Millisecond)
	}
	return ""
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{
		Options: func(opts *vm.Options) { opts.Cancel = true },
	}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := yaegi.ExecuteContext(ctx, "Main", io.Discard)
	if !errors.Is(err, vm.ErrCanceled) {
		t.Fatalf("got %v, want %v", err, vm.ErrCanceled)
	}
}

func Test_Yaegi2_AOTNoCopies(t *testing.T) {
	if len(vm.AOTPackages()) != 0 {
		t.Skip("宿主注册了 AOT 副本")
	}

	root := t.TempDir()
	yaegi := &Yaegi2{}
	defer yaegi.Close()
	yaegi.SetPath(root, "pages/aot.go")
	if err := yaegi.ParseText("pages/aot.go", "package main\n\nfunc Main() string { return \"ok\" }\n"); err != nil {
		t.Fatalf("ParseText: %v", err)
	}

	rt := yaegi.cur.Load()
	if rt == nil {
		t.Fatal("no runtime snapshot")
	}

	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("Main", buf); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got, want := buf.String(), "ok"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_AOTCopies 副本清单与版本：本包不注册任何副本，所以默认是空的
// （宿主 import 了自己的 aotgen 输出包之后才非空）。
func Test_Yaegi2_AOTCopies(t *testing.T) {
	t.Logf("copies=%v versions=%v", Yaegi2AOTCopies(), Yaegi2AOTGoVersions())
	for _, p := range Yaegi2AOTCopies() {
		if p == "" {
			t.Error("empty import path in Yaegi2AOTCopies")
		}
	}
}

// Test_Yaegi2_AOTFallback 副本被弃用的观测点：没 Parse 时是 nil，Parse 之后
// 是一个可安全修改的副本（不会影响解释器内部状态）。
func Test_Yaegi2_AOTFallback(t *testing.T) {
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	if got := yaegi.AOTFallback(); got != nil {
		t.Errorf("before Parse: got %v, want nil", got)
	}

	root := t.TempDir()
	yaegi.SetPath(root, "pages/fb.go")
	if err := yaegi.ParseText("pages/fb.go", "package main\n\nfunc Main() string { return \"ok\" }\n"); err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	fb := yaegi.AOTFallback()
	if fb != nil {
		fb["example.com/x"] = "mutated"
		if got := yaegi.AOTFallback(); got["example.com/x"] == "mutated" {
			t.Error("AOTFallback returns the machine's map: a caller could corrupt it")
		}
	}
	t.Logf("fallbacks=%v", yaegi.AOTFallback())
}
