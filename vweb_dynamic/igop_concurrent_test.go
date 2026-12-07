package vweb_dynamic

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/goplus/ixgo"
)

// igop 并发执行的回归测试。
//
// 背景：ixgo 的解释执行状态全在 ixgo.Interp 上，ixgo.Context.RunFunc 每次都会
// 新建 Interp；未开启 SupportMultipleInterp 时新建 Interp 会执行进程级
// reflectx.ResetAll()，因此并发调用 ctx.RunFunc 既不安全也会破坏同进程内
// 其它 Interp。本包改为 SupportMultipleInterp + Interp 池，这里的用例覆盖
// 并发正确性、重解析、关闭三种情况，应配合 -race 运行。

const igopConcSrc = `// igop
// entryName=abc
package main

import "fmt"

type counter struct {
	n int
}

func (c *counter) String() string {
	return fmt.Sprint(c.n)
}

func (c *counter) Add(v int) *counter {
	return &counter{n: c.n + v}
}

func abc(in any) string {
	var s fmt.Stringer = (&counter{n: 41}).Add(1)
	return s.String() + ":" + fmt.Sprint(in)
}
`

// Test_igop_concurrent 同一快照上并发执行，结果必须与入参一一对应。
func Test_igop_concurrent(t *testing.T) {
	ssa := &Ixgo{MaxConcurrency: 8}
	defer ssa.Close()
	ssa.SetPath("./testdata/wwwroot/igop", "pkg1.go")

	if err := ssa.ParseText("main.go", igopConcSrc); err != nil {
		t.Fatal(err)
	}

	const n = 200
	_, before, _ := ixgo.IcallStat()

	var wg sync.WaitGroup
	errs := make([]error, n)
	outs := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			buf := bytes.NewBuffer(nil)
			if err := ssa.Execute("", buf, i); err != nil {
				errs[i] = err
				return
			}
			outs[i] = buf.String()
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Errorf("goroutine %d: %v", i, errs[i])
			continue
		}
		if want := fmt.Sprintf("42:%d", i); outs[i] != want {
			t.Errorf("goroutine %d: got %q want %q", i, outs[i], want)
		}
	}

	// 执行期间借用/归还的 Interp 必须全部回收进池，不能泄漏 icall 槽位。
	if _, after, _ := ixgo.IcallStat(); after > before+ssa.concurrencyLimit()*16 {
		t.Errorf("icall 槽位疑似泄漏: before=%v after=%v", before, after)
	}
}

// Test_igop_concurrent_reparse 执行过程中重解析：旧快照的 Execute 不受影响，
// 旧快照的 Interp 在归还时释放。
func Test_igop_concurrent_reparse(t *testing.T) {
	ssa := &Ixgo{MaxConcurrency: 4}
	defer ssa.Close()
	ssa.SetPath("./testdata/wwwroot/igop", "pkg1.go")

	if err := ssa.ParseText("main.go", igopConcSrc); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			buf := bytes.NewBuffer(nil)
			if err := ssa.Execute("", buf, i); err != nil {
				errs <- err
			}
		}(i)
	}
	// 并发重解析若干次
	for i := 0; i < 4; i++ {
		src := strings.Replace(igopConcSrc, "41", fmt.Sprint(41+i), 1)
		if err := ssa.ParseText("main.go", src); err != nil {
			t.Errorf("reparse %d: %v", i, err)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// 新快照必须可用且结果正确
	buf := bytes.NewBuffer(nil)
	if err := ssa.Execute("", buf, 7); err != nil {
		t.Fatal(err)
	}
	if want := "45:7"; buf.String() != want {
		t.Fatalf("got %q want %q", buf.String(), want)
	}
}

// Test_igop_close_concurrent 执行过程中 Close：不 panic、不泄漏、等待中的借用能被唤醒。
func Test_igop_close_concurrent(t *testing.T) {
	ssa := &Ixgo{MaxConcurrency: 2}
	ssa.SetPath("./testdata/wwwroot/igop", "pkg1.go")
	if err := ssa.ParseText("main.go", igopConcSrc); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			buf := bytes.NewBuffer(nil)
			if err := ssa.Execute("", buf, i); err != nil && err != errTemplateNotParse {
				t.Errorf("goroutine %d: %v", i, err)
			}
		}(i)
	}
	if err := ssa.Close(); err != nil {
		t.Error(err)
	}
	wg.Wait()

	// 关闭后执行应返回未解析错误
	if err := ssa.Execute("", bytes.NewBuffer(nil), 1); err != errTemplateNotParse {
		t.Errorf("after close: got %v want %v", err, errTemplateNotParse)
	}
}