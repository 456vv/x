package vweb_dynamic

import (
	"bytes"
	"strings"
	"testing"

	"github.com/traefik/yaegi/v2/vm"
)

// Test_Yaegi2_Host_NativeKeepsTags 没有 AOT 副本时的安全模式，native 标准库
// 仍然拿得到页面的字段名、结构体 tag 与顶层接口方法：
// json 用 json:"n" 这样的 tag，sort.Interface 也被调用（stdsyms 的包装器）。
func Test_Yaegi2_Host_NativeKeepsTags(t *testing.T) {
	if len(vm.AOTPackages()) != 0 {
		t.Skip("宿主注册了 AOT 副本：本测试说的是没有副本时的行为")
	}

	const src = `// entryName=Main
package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type item struct {
	Name string ` + "`json:\"n\"`" + `
	Age  int    ` + "`json:\"age,omitempty\"`" + `
}

type byAge []item

func (s byAge) Len() int           { return len(s) }
func (s byAge) Less(i, j int) bool { return s[i].Age < s[j].Age }
func (s byAge) Swap(i, j int)      { s[i], s[j] = s[j], s[i] }

func Main() string {
	b, err := json.Marshal(item{Name: "vweb", Age: 3})
	s := byAge{{Name: "b", Age: 2}, {Name: "a", Age: 1}}
	sort.Sort(s)
	return strings.Join([]string{string(b), fmt.Sprint(err), s[0].Name}, " | ")
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	if err := yaegi.ParseText("page.go", src); err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	buf := bytes.NewBuffer(nil)
	if err := yaegi.Execute("Main", buf); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got, want := buf.String(), `{"n":"vweb","age":3} | <nil> | a`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Test_Yaegi2_Host_NativeLostMethod 没有 AOT 副本时，native 的 encoding/xml
// （以及 encoding/json）**不会**调用嵌套值的方法——这种"静默错值"正是 yaegi v2
// 在载入期拦住并提示开 AOT 的地方（vm/lostmethods.go）：页面被拒绝，而不是拿到
// 一个错的结果。要用就只给这几个包生成副本，体积是 aot/all 的零头。
func Test_Yaegi2_Host_NativeLostMethod(t *testing.T) {
	if len(vm.AOTPackages()) != 0 {
		t.Skip("宿主注册了 AOT 副本：本测试说的是没有副本时的行为")
	}

	const src = `// entryName=Main
package main

import "encoding/xml"

type item struct{ Name string }

func (i item) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	return e.EncodeElement("XML-METHOD", start)
}

func Main() (string, error) {
	b, err := xml.Marshal(item{Name: "x"})
	return string(b), err
}
`
	yaegi := &Yaegi2{Host: &Yaegi2Host{}}
	defer yaegi.Close()
	err := yaegi.ParseText("page.go", src)
	if err == nil {
		t.Fatal("want a load error, got nil")
	}
	for _, want := range []string{"MarshalXML", "AOT mode"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err.Error(), want)
		}
	}
}
