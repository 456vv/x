// entryName=Main
//
// yaegi（v1）/ yaegi2 共用的基准页面：渲染「标题 + 列表」。
//
// 结果必须与另外四个引擎逐字节一致（bench_test.go 的 TestBenchWorkloadParity）：
//
//	benchDot{Title: "T", Items: [1 2 3]} → "T|0:1;1:2;2:3;"
//
// 点对象只取一次（this.Get），列表用类型断言换成真实的 []int 后原生遍历，
// 这是 Go 页面里最省的做法；逐项走反射（this.Get(items, i)）会更慢。
package main

import (
	"strconv"
	"this"
)

func Main(dot interface{}) string {
	title, _ := this.Get(dot, "Title")
	items, _ := this.Get(dot, "Items")

	out := make([]byte, 0, 256)
	if s, ok := title.(string); ok {
		out = append(out, s...)
	}
	out = append(out, '|')
	if vals, ok := items.([]int); ok {
		for i, v := range vals {
			out = strconv.AppendInt(out, int64(i), 10)
			out = append(out, ':')
			out = strconv.AppendInt(out, int64(v), 10)
			out = append(out, ';')
		}
	}
	return string(out)
}
