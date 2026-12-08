// entryName=Main
//
// 纯执行基准页面（点对象就是一个 []int，没有任何字段查找）：
//
//	[]int{1, 2, 3} → "0:1;1:2;2:3;"
//
// 与 WASM 的 RenderFlat（扁平参数）对照，用来把「引擎执行成本」与
// 「点对象桥接成本」分开看。
package main

import (
	"strconv"
)

func Main(dot interface{}) string {
	vals, _ := dot.([]int)

	out := make([]byte, 0, 4096)
	for i, v := range vals {
		out = strconv.AppendInt(out, int64(i), 10)
		out = append(out, ':')
		out = strconv.AppendInt(out, int64(v), 10)
		out = append(out, ';')
	}
	return string(out)
}
