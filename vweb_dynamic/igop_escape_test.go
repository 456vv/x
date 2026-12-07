package vweb_dynamic

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 本文件是 igop.go 里那条"硬约束"的护栏：
//
//	页面代码不得让 goroutine 活过入口函数返回。
const (
	escapeSrcAnon = `// entryName=abc
package main

func abc(in any) string {
	go func() {}()
	return "ok"
}
`

	escapeSrcNamed = `// entryName=abc
package main

func worker(n int) {}

func abc(in any) string {
	go worker(1)
	return "ok"
}
`

	escapeSrcNested = `// entryName=abc
package main

func kick() { go func() {}() }

func abc(in any) string {
	kick()
	return "ok"
}
`

	// 控制组：同样的结构，但没有 go 语句。
	escapeSrcClean = `// entryName=abc
package main

func worker(n int) int { return n }

func abc(in any) string {
	worker(1)
	return "ok"
}
`
)

func Test_igop_escape_rejected(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"匿名函数", escapeSrcAnon},
		{"具名函数", escapeSrcNamed},
		{"嵌套在别的函数里", escapeSrcNested},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pg := &Ixgo{}
			defer pg.Close()
			pg.SetPath(t.TempDir(), "main.go")

			if err := pg.ParseText("main.go", tc.src); err == nil {
				t.Fatal("ParseText: got nil, want error about goroutine escape")
			}
		})
	}

	// 控制组：没有 go 语句的页面必须照常解析，避免误杀。
	t.Run("控制组", func(t *testing.T) {
		pg := &Ixgo{}
		defer pg.Close()
		pg.SetPath(t.TempDir(), "main.go")
		if err := pg.ParseText("main.go", escapeSrcClean); err != nil {
			t.Fatalf("clean page should parse: %v", err)
		}
		buf := bytes.NewBuffer(nil)
		if err := pg.Execute("", buf, 1); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := buf.String(); got != "ok" {
			t.Errorf("got %q, want %q", got, "ok")
		}
	})
}

func Test_igop_escape_rejected_extend_file(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "helper.go")
	if err := os.WriteFile(helper, []byte(`package main

func kick() { go func() {}() }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	page := `// entryName=abc
// file=helper.go
package main

func abc(in any) string {
	kick()
	return "ok"
}
`

	pg := &Ixgo{}
	defer pg.Close()
	pg.SetPath(root, "main.go")

	if err := pg.ParseText("main.go", page); err == nil {
		t.Fatal("ParseText: got nil, want error about goroutine escape")
	}
}

// Test_igop_escape_allowed GoroutineAllow 放行"返回前 join"的写法。
// 这也是该策略存在的理由：静态检查分不清 go 出去的 goroutine 有没有被 join。
func Test_igop_escape_allowed(t *testing.T) {
	const src = `// entryName=abc
// goroutineAllow=true
package main

func abc(in any) string {
	done := make(chan string, 1)
	go func() { done <- "joined" }()
	return <-done
}
`

	pg := &Ixgo{}
	defer pg.Close()
	pg.SetPath(t.TempDir(), "main.go")
	if err := pg.ParseText("main.go", src); err != nil {
		t.Fatalf("goroutineAllow should parse: %v", err)
	}

	buf := bytes.NewBuffer(nil)
	if err := pg.Execute("", buf, 1); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := buf.String(); got != "joined" {
		t.Errorf("got %q, want %q", got, "joined")
	}
}

// Test_igop_escape_write_after_return 固化 demo 1 的现象：
// Execute 已经返回、结果已经写给调用方之后，页面的后台 goroutine 还在往 out 里写。
//
// 用 gate/done 两个 channel 建立 happens-before，所以本用例在 -race 下是绿的；
// 它断言的是"写入发生在 Execute 返回之后"这件事本身（HTTP 里就是往已经交还给
// 服务器的 ResponseWriter 写）。
func Test_igop_escape_write_after_return(t *testing.T) {
	const src = `// entryName=abc
// goroutineAllow=true
package main

import "bytes"

func abc(in any, gate chan struct{}, done chan struct{}) string {
	buf := in.(*bytes.Buffer)
	go func() {
		<-gate
		buf.WriteString("[后台写入]")
		close(done)
	}()
	return "main"
}
`

	pg := &Ixgo{MaxConcurrency: 1}
	defer pg.Close()
	pg.SetPath(t.TempDir(), "main.go")
	if err := pg.ParseText("main.go", src); err != nil {
		t.Fatalf("ParseText: %v", err)
	}

	gate := make(chan struct{})
	done := make(chan struct{})
	out := bytes.NewBuffer(nil)
	if err := pg.Execute("", out, out, gate, done); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// Execute 返回的那一刻，后台 goroutine 还堵在 <-gate 上。
	if got := out.String(); got != "main" {
		t.Fatalf("right after Execute: got %q, want %q", got, "main")
	}

	close(gate)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("后台 goroutine 没有跑起来")
	}

	if got, want := out.String(), "main[后台写入]"; got != want {
		t.Errorf("after Execute returned: got %q, want %q", got, want)
	}
}

// Test_igop_escape_crosstalk 固化 demo 2 的现象：MaxConcurrency=1 时，
// 请求 A 的逃逸 goroutine 读到的是请求 B 写进去的包级变量。
//
// 顺序由 channel 保证（B 的 Execute 返回 → close(gate) → A 的 goroutine 才读 who），
// 因此 -race 下是绿的；它断言的是"串号"这件事本身。
func Test_igop_escape_crosstalk(t *testing.T) {
	const src = `// entryName=abc
// goroutineAllow=true
package main

var who string

func abc(gate chan struct{}, res chan string, tag string) string {
	who = tag
	if tag == "A" {
		go func() {
			<-gate
			res <- who
		}()
	}
	return "req-" + tag
}
`

	pg := &Ixgo{MaxConcurrency: 1}
	defer pg.Close()
	pg.SetPath(t.TempDir(), "main.go")
	if err := pg.ParseText("main.go", src); err != nil {
		t.Fatalf("ParseText: %v", err)
	}

	gate := make(chan struct{})
	res := make(chan string, 1)

	outA := bytes.NewBuffer(nil)
	if err := pg.Execute("", outA, gate, res, "A"); err != nil {
		t.Fatalf("Execute A: %v", err)
	}
	// 池上限是 1，B 必然借到 A 用过的那个 Interp。
	outB := bytes.NewBuffer(nil)
	if err := pg.Execute("", outB, gate, res, "B"); err != nil {
		t.Fatalf("Execute B: %v", err)
	}
	if got := outA.String() + outB.String(); got != "req-Areq-B" {
		t.Fatalf("got %q", got)
	}

	close(gate)
	select {
	case got := <-res:
		// A 的 goroutine 在 A 的请求早就结束之后，读到的是 B 写的 who。
		if got != "B" {
			t.Errorf("A 的逃逸 goroutine 读到 who=%q, want %q（包级变量没有串？）", got, "B")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("A 的逃逸 goroutine 没有跑起来")
	}
}

// icallChildEnv 标记"当前进程是 icall 用例的子进程"。
const icallChildEnv = "IGOP_ICALL_CHILD"

// icallSrcP / icallSrcQ 是两个结构完全相同、方法体不同的页面。
//
// P 的入口函数起一个 goroutine，等 Interp 被 Close（桩位被回收）之后才去调
// PStr.String()；Q 上线时从 reflectx 的全局池里重新分配桩位，很可能正好拿到
// P 刚释放的那个，于是 P 的 goroutine 会执行 Q 的方法体。
//
// 方法调用包在 defer/recover 里：如果桩位已经被清空（used[index] == nil），
// 宿主侧会 nil 解引用 panic，包一层至少能拿到 PANIC 文本；包不住也没关系 ——
// 子进程直接死，父进程按"进程被拖死"处理。
const icallSrcP = `// entryName=abc
// goroutineAllow=true
package main

import "fmt"

type PStr struct{}

func (PStr) String() string { return "P" }

func abc(gate chan struct{}, res chan string) string {
	go func() {
		<-gate
		fmt.Println("READY")
		s := func() (s string) {
			defer func() {
				if e := recover(); e != nil {
					s = fmt.Sprint("PANIC:", e)
				}
			}()
			return fmt.Sprint(PStr{})
		}()
		res <- s
	}()
	return "P:main"
}
`

const icallSrcQ = `// entryName=abc
package main

import "fmt"

type QStr struct{}

func (QStr) String() string { return "Q" }

func abc() string {
	return fmt.Sprint("Q:main/", QStr{})
}
`

// Test_igop_escape_icall_reuse 固化 demo 3 的现象：Interp 被 Close 释放后，
// 它在 reflectx 里的 icall 桩位会被别的 Interp 复用，逃逸 goroutine 的接口方法
// 调用于是跳进**另一个页面**的方法体。
//
// 必须放子进程跑：桩位为空时逃逸 goroutine 会 nil 解引用 panic，而那个 panic
// 发生在页面自己的 goroutine 里，没人 recover —— 直接干掉整个测试进程。
//
// 判定：
//   - 拿到 "Q"          → 复现（调到别的页面）✅
//   - 拿到 "PANIC:..."  → 复现（桩位已空）✅
//   - 子进程崩了        → 复现（宿主进程被拖死）✅
//   - 拿到 "P"          → 没复现：icall 桩位不再被复用/释放变保守了，
//     这条护栏的前提变了，需要重新评估 ❌
func Test_igop_escape_icall_reuse(t *testing.T) {
	if os.Getenv(icallChildEnv) == "1" {
		runIcallChild(t)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^Test_igop_escape_icall_reuse$")
	cmd.Env = append(os.Environ(), icallChildEnv+"=1")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	runErr := cmd.Run()
	out := buf.String()

	if ctx.Err() != nil {
		t.Fatalf("子进程超时（逃逸 goroutine 卡死了？）：\n%s", out)
	}

	if got, ok := icallResult(out); ok {
		switch {
		case got == "Q":
			t.Logf("已复现：P 的逃逸 goroutine 执行了页面 Q 的方法（icall 桩位被复用）")
		case strings.HasPrefix(got, "PANIC:"):
			t.Logf("已复现：桩位已空，P 的逃逸 goroutine 里 panic（%s）", got)
		case got == "P":
			t.Fatalf("逃逸 goroutine 仍然调到了页面 P 自己的方法：icall 桩位的复用行为可能已改变，"+
				"这条护栏的前提需要重新评估。子进程输出：\n%s", out)
		default:
			t.Fatalf("子进程返回了意料之外的结果 %q：\n%s", got, out)
		}
		return
	}

	// 没有 RESULT：进程在 READY 之后死掉了 —— 同样是危害。
	if runErr != nil && strings.Contains(out, "READY") {
		t.Logf("已复现：子进程在逃逸 goroutine 里崩溃（%v），宿主进程被一起拖死", runErr)
		return
	}
	t.Fatalf("子进程没跑到结果点（err=%v），疑似测试脚手架问题：\n%s", runErr, out)
}

// runIcallChild 是子进程侧：跑场景，把结果用 RESULT:<text> 打到 stdout，然后退出。
func runIcallChild(t *testing.T) {
	root := t.TempDir()
	fail := func(format string, args ...any) {
		fmt.Printf("CHILD-ERROR: "+format+"\n", args...)
		os.Exit(3)
	}

	pgP := &Ixgo{MaxConcurrency: 1}
	pgP.SetPath(root, "main.go")
	if err := pgP.ParseText("main.go", icallSrcP); err != nil {
		fail("parse P: %v", err)
	}
	gate := make(chan struct{})
	res := make(chan string, 1)
	if err := pgP.Execute("", bytes.NewBuffer(nil), gate, res); err != nil {
		fail("execute P: %v", err)
	}
	// 关键一步：Close 释放 P 的 Interp，它在 reflectx 里占的 icall 桩位回到全局池。
	pgP.Close()

	// 页面 Q 上线：新建 Interp 时重新分配桩位，LIFO 大概率拿到 P 刚释放的那些。
	pgQ := &Ixgo{MaxConcurrency: 1}
	pgQ.SetPath(root, "main.go")
	if err := pgQ.ParseText("main.go", icallSrcQ); err != nil {
		fail("parse Q: %v", err)
	}
	outQ := bytes.NewBuffer(nil)
	if err := pgQ.Execute("", outQ); err != nil {
		fail("execute Q: %v", err)
	}
	if got := outQ.String(); got != "Q:main/Q" {
		fail("unexpected Q output %q", got)
	}

	close(gate) // 放开 P 的逃逸 goroutine

	select {
	case s := <-res:
		fmt.Println("RESULT:" + s)
	case <-time.After(10 * time.Second):
		fmt.Println("RESULT:TIMEOUT")
	}
	os.Exit(0)
}

// icallResult 从子进程输出里取 RESULT:<text> 这一行。
func icallResult(out string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if v, ok := strings.CutPrefix(line, "RESULT:"); ok {
			return v, true
		}
	}
	return "", false
}
