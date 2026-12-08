// Command benchreport 把 `go test -bench` 的输出整理成可对比的 Markdown 表格，
// 生成 docs/benchmark.md。
//
// 用法（在仓库根目录）：
//
//	go test -run '^$' -bench 'BenchmarkParse' -benchmem -cpu 1 -benchtime 5x -timeout 0 ./ > parse.txt
//	go test -run '^$' -bench 'BenchmarkExecute' -benchmem -cpu 1,2,4,8 -benchtime 200ms -count 3 -timeout 0 ./ > exec.txt
//	go run ./internal/benchreport -in parse.txt -in exec.txt -out docs/benchmark.md
//
// 同一组（名字 + GOMAXPROCS）出现多次时取 ns/op 最小值（-count N 取最好成绩），
// 这是 Go 基准常见的做法：噪声只会让数字变差。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// sample 是一条基准结果。
type sample struct {
	name    string  // 去掉 -N 后缀的基准名
	cpu     int     // GOMAXPROCS（名字后缀 -N）
	nsOp    float64 // ns/op
	bytesOp float64 // B/op
	allocs  float64 // allocs/op
}

var cpuSuffix = regexp.MustCompile(`-(\d+)$`)

// cpuModel 从 go test 输出里的 "cpu: ..." 行提取（第一份文件为准）。
var cpuModel string

// parseFile 解析一份 go test -bench 输出。
func parseFile(path string, out map[string]*sample) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "cpu: ") && cpuModel == "" {
			cpuModel = strings.TrimSpace(strings.TrimPrefix(line, "cpu: "))
			continue
		}
		if !strings.HasPrefix(line, "Benchmark") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		s := &sample{name: fields[0], cpu: 1}
		if m := cpuSuffix.FindStringSubmatch(s.name); m != nil {
			s.name = s.name[:len(s.name)-len(m[0])]
			s.cpu, _ = strconv.Atoi(m[1])
		}
		for i, f := range fields {
			if i == 0 || i == len(fields)-1 {
				continue
			}
			v, err := strconv.ParseFloat(f, 64)
			if err != nil {
				continue
			}
			switch fields[i+1] {
			case "ns/op":
				s.nsOp = v
			case "B/op":
				s.bytesOp = v
			case "allocs/op":
				s.allocs = v
			}
		}
		if s.nsOp == 0 {
			continue
		}
		key := fmt.Sprintf("%s|%d", s.name, s.cpu)
		if old, ok := out[key]; !ok || s.nsOp < old.nsOp {
			out[key] = s
		}
	}
	return sc.Err()
}

// get 取一条结果；缺失时返回 nil。
func get(m map[string]*sample, name string, cpu int) *sample {
	return m[fmt.Sprintf("%s|%d", name, cpu)]
}

// getAny 取某个基准在所有 GOMAXPROCS 下的最好成绩。
func getAny(m map[string]*sample, name string) *sample {
	var best *sample
	prefix := name + "|"
	for k, s := range m {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if best == nil || s.nsOp < best.nsOp {
			best = s
		}
	}
	return best
}

// ns 把 ns/op 格式化成好读的时长。
func ns(v float64) string {
	switch {
	case v >= 1e9:
		return fmt.Sprintf("%.2f s", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.2f ms", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.2f µs", v/1e3)
	default:
		return fmt.Sprintf("%.0f ns", v)
	}
}

// ops 把 ns/op 换算成每秒次数。
func ops(v float64) string {
	n := 1e9 / v
	switch {
	case n >= 1e6:
		return fmt.Sprintf("%.2fM", n/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1fk", n/1e3)
	default:
		return fmt.Sprintf("%.0f", n)
	}
}

// ratio 返回 v/base 的倍数文本（v 比 base 慢多少）。
func ratio(v, base float64) string {
	if base <= 0 || v <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f×", v/base)
}

func main() {
	var ins multiFlag
	out := flag.String("out", "docs/benchmark.md", "输出的 Markdown 文件")
	gover := flag.String("gover", runtime.Version(), "写入文档的 Go 版本")
	flag.Var(&ins, "in", "go test -bench 输出文件（可重复）")
	flag.Parse()

	if len(ins) == 0 {
		fmt.Fprintln(os.Stderr, "至少需要一个 -in 文件")
		os.Exit(2)
	}

	samples := make(map[string]*sample)
	for _, p := range ins {
		if err := parseFile(p, samples); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", p, err)
			os.Exit(1)
		}
	}
	if len(samples) == 0 {
		fmt.Fprintln(os.Stderr, "没有解析到任何 Benchmark 结果")
		os.Exit(1)
	}

	doc := render(samples, *gover)
	if err := os.WriteFile(*out, []byte(doc), 0o666); err != nil {
		fmt.Fprintf(os.Stderr, "写 %s: %v\n", *out, err)
		os.Exit(1)
	}
	fmt.Printf("已生成 %s（%d 条结果）\n", *out, len(samples))
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// ---- 报告内容 ----

var engines = []string{"template", "yaegi", "yaegi2", "wazero", "wazy"}

// engineNames 是纯名字（正文用），engineNotes 是表格里的「名字 + 一句话」。
var engineNames = map[string]string{
	"template": "Template",
	"yaegi":    "Yaegi",
	"yaegi2":   "Yaegi2",
	"wazero":   "Wazero",
	"wazy":     "Wazy",
}

var engineNotes = map[string]string{
	"template": "`Template`（text/template）",
	"yaegi":    "`Yaegi`（yaegi v1 解释器）",
	"yaegi2":   "`Yaegi2`（yaegi v2，页面包）",
	"wazero":   "`Wazero`（core WASM）",
	"wazy":     "`Wazy`（core WASM）",
}

// workloads 是执行基准的三组负载：名字 -> 说明。
var workloads = []struct {
	key   string
	title string
	desc  string
}{
	{"page8", "page8", "结构体点对象（Title + 8 项）→ 一次完整页面渲染"},
	{"page256", "page256", "结构体点对象（Title + 256 项）→ 观察逐项开销"},
	{"pure256", "pure256", "点对象就是 256 项数组（WASM 走扁平参数）→ 纯引擎执行"},
}

func render(m map[string]*sample, gover string) string {
	var b strings.Builder

	cpuLine := "unknown"
	cpus := map[int]bool{}
	for _, s := range m {
		cpus[s.cpu] = true
	}
	hasCPU := make([]int, 0, len(cpus))
	for c := range cpus {
		hasCPU = append(hasCPU, c)
	}
	sort.Ints(hasCPU)
	if len(hasCPU) > 0 {
		cpuLine = strconv.Itoa(hasCPU[len(hasCPU)-1])
	}

	b.WriteString("# 引擎性能基准：template / yaegi / yaegi2 / wazero / wazy\n\n")
	b.WriteString("> 本文由 [`internal/benchreport`](../internal/benchreport/main.go) 从 `go test -bench` 的输出自动生成，\n")
	b.WriteString("> 数字可复现（命令见文末）。**同一份工作、逐字节相同的输出**是这些表格能横向对比的前提，\n")
	b.WriteString("> 由 [`TestBenchWorkloadParity`](../bench_test.go) 守住。\n\n")

	b.WriteString("## 测试环境\n\n")
	b.WriteString("| 项 | 值 |\n|---|---|\n")
	b.WriteString(fmt.Sprintf("| CPU | %s |\n", orUnknown(cpuModel)))
	b.WriteString(fmt.Sprintf("| 操作系统 / 架构 | `%s/%s` |\n", runtime.GOOS, runtime.GOARCH))
	b.WriteString(fmt.Sprintf("| Go | `%s` |\n", gover))
	b.WriteString(fmt.Sprintf("| GOMAXPROCS 上限 | %s（并行基准按 1/2/4/8 各跑一遍） |\n", cpuLine))
	b.WriteString("| 运行时依赖 | wazero `v1.12.0`、wazy `v0.8.2`、yaegi `v0.16.3`、yaegi `v2.0.1` |\n")
	b.WriteString("| 计时 | `go test -bench`，`-benchmem`，`-count 3` 取最好成绩 |\n\n")
	b.WriteString("> 这是一台 2013 年的 4 核 8 线程笔记本，用标准库基准校准比现代台式机慢约 5 倍。\n")
	b.WriteString("> **请以「相对最快」和「引擎之间的倍数」为主**，绝对耗时换台机器就会变。\n")
	b.WriteString("> WASM 的数字波动更大：每次 `Execute` 都要分配一块线性内存（512 KiB），受 GC 与内存带宽影响。\n\n")

	b.WriteString("## 负载定义\n\n")
	b.WriteString("五个引擎各自用**自己最自然的写法**完成同一件事：把「标题 + 列表」渲染成 `T|0:1;1:2;...;`。\n")
	b.WriteString("页面源码、guest 源码与上次跑出来的原始数据都在 [`testdata/bench/`](../testdata/bench)：\n\n")
	b.WriteString("| 负载 | 页面 | 数据 | 说明 |\n|---|---|---|---|\n")
	b.WriteString("| `page8` | 五个引擎各一份等价页面 | `Title=\"T\"` + 8 项 | 小页面，固定开销占比高 |\n")
	b.WriteString("| `page256` | 同上 | `Title=\"T\"` + 256 项 | 逐项开销可见 |\n")
	b.WriteString("| `pure256` | 纯执行页面（无字段查找） | 256 项数组 | 点对象→页面的桥不参与逐项循环 |\n\n")
	b.WriteString("各引擎的点对象访问方式（这就是它们之间的真实差异）：\n\n")
	b.WriteString("| 引擎 | page8 / page256 | pure256 |\n|---|---|---|\n")
	b.WriteString("| `Template` | `{{range $i,$v := .Items}}`（text/template 反射逐项取值） | `{{range $i,$v := .}}` |\n")
	b.WriteString("| `Yaegi` / `Yaegi2` | `this.Get` 取一次字段，再 `items.([]int)` 原生遍历 | `dot.([]int)` 原生遍历 |\n")
	b.WriteString("| `Wazero` / `Wazy` | `tf_root_get_path` + `tf_root_get` + `tf_stringify` 逐项取值 | `[]int32` 扁平参数，guest 内直接遍历 |\n\n")
	b.WriteString("> WASM 的 `tf_*` 桥每取一个值都要过一次宿主反射 + `fmt.Sprint`，所以 `page*` 里 WASM 的逐项成本\n")
	b.WriteString("> 明显高于 `pure256`；这是桥的成本，不是 VM 的成本（两者相减即可分离，见下面的「每项 / 固定开销」）。\n")
	b.WriteString("> 想把这部分压下去，见 [wasm-performance.md](wasm-performance.md)：批量取数把每项 6.3 µs 降到 2.1 µs，\n")
	b.WriteString("> 扁平参数降到 1.5 µs，关掉 Wazero 每次调用上的 ctx 监听还能再省 ~1 ms 固定开销。\n\n")
	b.WriteString("**读表指南**：`ns/op` 是「渲染一次页面」的墙钟耗时（越小越好）；「相对最快」是把同一列最快的引擎\n")
	b.WriteString("记为 1.00× 后各引擎的倍数；「每项 / 固定开销」由 `page8` 与 `page256` 两点线性反推，\n")
	b.WriteString("把「一次执行的固定成本」和「每一项的边际成本」分开看。\n\n")

	// ---- 1. Parse ----
	b.WriteString("## 1. 载入（Parse）：热重载一次页面的成本\n\n")
	b.WriteString("`Parse*` 是「改完页面立刻生效」的代价：构造引擎 + 解析 + 编译 + 发布快照。\n")
	b.WriteString("每轮都新建实例（等价于热重载），编译缓存与 yaegi2 的生成物在预热阶段已建好。\n\n")
	b.WriteString("| 引擎 | 载入一次 | 次/秒 | 内存/次 | 分配/次 | 相对最快 |\n|---|---|---|---|---|---|\n")
	var parseBest float64
	for _, e := range engines {
		if s := getAny(m, "BenchmarkParse/"+e); s != nil && (parseBest == 0 || s.nsOp < parseBest) {
			parseBest = s.nsOp
		}
	}
	for _, e := range engines {
		s := getAny(m, "BenchmarkParse/"+e)
		if s == nil {
			b.WriteString(fmt.Sprintf("| %s | - | - | - | - | - |\n", engineNotes[e]))
			continue
		}
		b.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %.0f | %s |\n",
			engineNotes[e], ns(s.nsOp), ops(s.nsOp), byteSize(s.bytesOp), s.allocs, ratio(s.nsOp, parseBest)))
	}
	b.WriteString("\n")

	// ---- 2. 串行执行 ----
	b.WriteString("## 2. 执行（串行 / 解释执行）\n\n")
	b.WriteString("单 goroutine 连续调用 `Execute`，等价于「一个请求接一个请求」的解释执行成本。\n\n")
	b.WriteString("| 引擎 | page8 | page256 | pure256 | page256 每项 | page256 固定 |\n|---|---|---|---|---|---|\n")
	best := map[string]float64{}
	for _, w := range workloads {
		for _, e := range engines {
			if s := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/serial", 8); s != nil {
				if best[w.key] == 0 || s.nsOp < best[w.key] {
					best[w.key] = s.nsOp
				}
			}
		}
	}
	for _, e := range engines {
		row := func(w string) string {
			s := get(m, "BenchmarkExecute/"+e+"/"+w+"/serial", 8)
			if s == nil {
				return "-"
			}
			return ns(s.nsOp)
		}
		per, fixed := "-", "-"
		if s8, s256 := get(m, "BenchmarkExecute/"+e+"/page8/serial", 8), get(m, "BenchmarkExecute/"+e+"/page256/serial", 8); s8 != nil && s256 != nil {
			p := (s256.nsOp - s8.nsOp) / 248
			per = ns(p)
			fixed = ns(s8.nsOp - 8*p)
		}
		b.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s | %s |\n",
			engineNotes[e], row("page8"), row("page256"), row("pure256"), per, fixed))
	}
	b.WriteString("\n")

	b.WriteString("吞吐（次/秒，越大越好）：\n\n")
	b.WriteString("| 引擎 | page8 | page256 | pure256 |\n|---|---|---|---|\n")
	for _, e := range engines {
		var cells []string
		for _, w := range workloads {
			if s := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/serial", 8); s != nil {
				cells = append(cells, ops(s.nsOp))
			} else {
				cells = append(cells, "-")
			}
		}
		b.WriteString(fmt.Sprintf("| %s | %s |\n", engineNotes[e], strings.Join(cells, " | ")))
	}
	b.WriteString("\n")

	b.WriteString("相对最快（倍数越小越快，1.00× 为该负载最快）：\n\n")
	b.WriteString("| 引擎 | page8 | page256 | pure256 |\n|---|---|---|---|\n")
	for _, e := range engines {
		var cells []string
		for _, w := range workloads {
			if s := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/serial", 8); s != nil {
				cells = append(cells, ratio(s.nsOp, best[w.key]))
			} else {
				cells = append(cells, "-")
			}
		}
		b.WriteString(fmt.Sprintf("| %s | %s |\n", engineNotes[e], strings.Join(cells, " | ")))
	}
	b.WriteString("\n")

	// ---- 3. 并行 ----
	b.WriteString("## 3. 执行（并行 / `RunParallel`）\n\n")
	b.WriteString("`b.RunParallel` 让固定数量的 goroutine 同时 `Execute`（同一引擎实例），\n")
	b.WriteString("`-cpu 1,2,4,8` 改变 GOMAXPROCS。表里是 ns/op（墙钟时间），越小吞吐越高。\n")
	b.WriteString("加速比 = 「串行基线」/「8 线程并行」，基线取第 2 节的 page 串行成绩（GOMAXPROCS=8）。\n\n")

	for _, w := range workloads {
		b.WriteString(fmt.Sprintf("### %s —— %s\n\n", w.title, w.desc))
		b.WriteString("| 引擎 | 串行基线 | 2 线程 | 4 线程 | 8 线程 | 加速比(8线程/串行) | 并行效率 |\n|---|---|---|---|---|---|---|\n")
		for _, e := range engines {
			serial := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/serial", 8)
			eight := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/parallel", 8)
			base := "-"
			if serial != nil {
				base = ns(serial.nsOp)
			}
			var cells []string
			for _, c := range []int{2, 4, 8} {
				if s := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/parallel", c); s != nil {
					cells = append(cells, ns(s.nsOp))
				} else {
					cells = append(cells, "-")
				}
			}
			sp, eff := "-", "-"
			if serial != nil && eight != nil && eight.nsOp > 0 {
				speedup := serial.nsOp / eight.nsOp
				sp = fmt.Sprintf("%.2f×", speedup)
				eff = fmt.Sprintf("%.0f%%", speedup/8*100)
			}
			b.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s |\n", engineNotes[e], base, strings.Join(cells, " | "), sp, eff))
		}
		b.WriteString("\n")
	}
	b.WriteString("> 并行效率 = 加速比 / 8。超过 100% 说明并行运行时 GC/调度反而让单次更快（基准噪声），\n")
	b.WriteString("> 低于 50% 说明瓶颈不在 CPU：WASM 的每请求实例化（分配一块线性内存）是典型例子。\n\n")

	// ---- 4. 汇总 ----
	b.WriteString("## 4. 汇总：几何平均相对成本\n\n")
	b.WriteString("把三组执行负载的「相对最快倍数」做几何平均（越小越好），用来一眼看整体量级。\n\n")
	b.WriteString("| 引擎 | 几何平均相对成本 | 说明 |\n|---|---|---|\n")
	type rank struct {
		name string
		v    float64
	}
	var ranks []rank
	for _, e := range engines {
		var sum float64
		var n int
		for _, w := range workloads {
			if s := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/serial", 8); s != nil && best[w.key] > 0 {
				sum += math.Log(s.nsOp / best[w.key])
				n++
			}
		}
		if n > 0 {
			ranks = append(ranks, rank{e, math.Exp(sum / float64(n))})
		}
	}
	sort.Slice(ranks, func(i, j int) bool { return ranks[i].v < ranks[j].v })
	for _, r := range ranks {
		b.WriteString(fmt.Sprintf("| %s | %.2f× | %s |\n", engineNotes[r.name], r.v, verdict(r.name)))
	}
	b.WriteString("\n")

	b.WriteString("## 结论\n\n")
	b.WriteString("### 数据速览\n\n")
	writeConclusions(&b, m, best)
	b.WriteString("\n")
	writeInsights(&b, m)
	b.WriteString("\n")
	b.WriteString("## 复现\n\n")
	b.WriteString("```bash\n")
	b.WriteString("# 1) 一致性：五个引擎的输出必须逐字节相同（否则下面的数字不可比）\n")
	b.WriteString("go test -run TestBenchWorkloadParity -v ./\n\n")
	b.WriteString("# 2) 载入成本（10 次 Parse，GOMAXPROCS=8）\n")
	b.WriteString("go test -run '^$' -bench BenchmarkParse -benchmem -cpu 8 -benchtime 10x -count 3 -timeout 0 ./ \\\n")
	b.WriteString("    > testdata/bench/results/parse.txt\n\n")
	b.WriteString("# 3) 执行成本（串行 + 并行 1/2/4/8 线程）\n")
	b.WriteString("go test -run '^$' -bench BenchmarkExecute -benchmem -cpu 1,2,4,8 -benchtime 200ms -count 3 -timeout 0 ./ \\\n")
	b.WriteString("    > testdata/bench/results/exec.txt\n\n")
	b.WriteString("# 4) 用原始数据生成这份文档\n")
	b.WriteString("go run ./internal/benchreport \\\n")
	b.WriteString("    -in testdata/bench/results/parse.txt \\\n")
	b.WriteString("    -in testdata/bench/results/exec.txt \\\n")
	b.WriteString("    -out docs/benchmark.md\n")
	b.WriteString("```\n\n")
	b.WriteString("> 上面两条命令的原始输出已经放在 [`testdata/bench/results/`](../testdata/bench/results)，\n")
	b.WriteString("> 只想重新排版/换算成别的机器数字时，直接跑第 4 步即可。\n")
	b.WriteString("> Windows `cmd.exe` 会吃掉 `-run '^$'` 里的 `^`，请改用 `-run=ZZZNOMATCH`。\n")
	b.WriteString("> WASM 的 guest 源码与构建命令见 [`testdata/bench/guest.go`](../testdata/bench/guest.go) 与\n")
	b.WriteString("> [`testdata/bench/readme.md`](../testdata/bench/readme.md)；换机器重跑即可得到该机器的数字。\n")

	return b.String()
}

// verdict 给每个引擎一句定位（静态文案）。
func verdict(engine string) string {
	switch engine {
	case "template":
		return "纯模板页面最快；页面只能是模板语法"
	case "yaegi":
		return "Go 页面可用，但逐项成本最高"
	case "yaegi2":
		return "Go 页面 + 沙箱/上限，比 v1 快数倍"
	case "wazero":
		return "强隔离；每次执行要实例化模块，小页面固定成本高"
	case "wazy":
		return "强隔离 + 组件支持；实例化比 wazero 便宜"
	}
	return ""
}

// val 取某个基准的 ns/op（缺失返回 0）。
func val(m map[string]*sample, name string, cpu int) float64 {
	if s := get(m, name, cpu); s != nil {
		return s.nsOp
	}
	return 0
}

// times 返回 a/b 的倍数文本（缺失时 "-"）。
func times(a, b float64) string {
	if a <= 0 || b <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f 倍", a/b)
}

// writeInsights 写「从数据里能读出的结论」，所有数字都从样本里算。
func writeInsights(b *strings.Builder, m map[string]*sample) {
	b.WriteString("### 怎么用这些数字\n\n")

	t8 := val(m, "BenchmarkExecute/template/page8/serial", 8)
	y28 := val(m, "BenchmarkExecute/yaegi2/page8/serial", 8)
	y8 := val(m, "BenchmarkExecute/yaegi/page8/serial", 8)
	t256 := val(m, "BenchmarkExecute/template/page256/serial", 8)
	y2256 := val(m, "BenchmarkExecute/yaegi2/page256/serial", 8)
	y256 := val(m, "BenchmarkExecute/yaegi/page256/serial", 8)

	b.WriteString(fmt.Sprintf("1. **模板最省，Go 页面看 Yaegi2**：`page8` 上 `Template` 比 `Yaegi2` 快 %s、比 `Yaegi` 快 %s；\n",
		times(y28, t8), times(y8, t8)))
	b.WriteString(fmt.Sprintf("   但页面一大（`page256`）`Yaegi2` 反超 `Template` %s——text/template 每个动作都要走反射，\n",
		times(t256, y2256)))
	b.WriteString("   而 Go 页面里 `items.([]int)` + `strconv.AppendInt` 是原生代码。\n")

	b.WriteString(fmt.Sprintf("2. **`Yaegi`（v1）已经不是首选**：同一份页面，v2 在 `page256` 上快 %s，\n", times(y256, y2256)))
	b.WriteString("   而且 v2 才有安全模式（`Yaegi2.Host`）、载入期检查与资源上限。\n")

	z8 := val(m, "BenchmarkExecute/wazero/page8/serial", 8)
	wz8 := val(m, "BenchmarkExecute/wazy/page8/serial", 8)
	wzp := val(m, "BenchmarkExecute/wazy/pure256/serial", 8)
	y2p := val(m, "BenchmarkExecute/yaegi2/pure256/serial", 8)
	b.WriteString(fmt.Sprintf("3. **WASM 的成本是「每请求一次实例化」**：`page8` 里 `Wazero` %s、`Wazy` %s，\n", ns(z8), ns(wz8)))
	b.WriteString("   几乎全是新建模块实例（含 512 KiB 线性内存）的钱；`pure256` 把这块摊薄后，\n")
	b.WriteString(fmt.Sprintf("   `Wazy` 只比 `Yaegi2` 慢 %s。所以 WASM 页面要**一次渲染更多内容**，别做大量极小页面。\n",
		times(wzp, y2p)))

	b.WriteString("4. **WASM 的并行要看用哪种取数方式**：`pure256`（扁平参数）能跑满多核；\n")
	b.WriteString("   `page256`（逐项 `tf_*`）几乎不涨甚至倒退——`tf_*` 的句柄表是引擎级共享的\n")
	b.WriteString("   （`envHandleTable.mu`），每个取值都要抢同一把锁。要么批量取（`tf_stringify_json` 一次拿整段 JSON），\n")
	b.WriteString("   要么把数据用扁平参数传进去。\n")

	var parses []string
	for _, e := range engines {
		if s := getAny(m, "BenchmarkParse/"+e); s != nil {
			parses = append(parses, fmt.Sprintf("`%s` %s", engineNames[e], ns(s.nsOp)))
		}
	}
	if len(parses) > 0 {
		b.WriteString(fmt.Sprintf("5. **热重载成本差几个数量级**：%s。频繁改页面时这一点比执行快慢更影响体验；\n",
			strings.Join(parses, "、")))
		b.WriteString("   WASM 的载入成本主要在重建 Runtime + wasip2 Host（每次 Parse 十几 MiB 分配）。\n")
	}
}

// writeConclusions 用数据说话：最快/最慢、WASM 的固定开销、并行加速比。
func writeConclusions(b *strings.Builder, m map[string]*sample, best map[string]float64) {
	// 每个负载的最快引擎
	for _, w := range workloads {
		var fast, slow string
		var fv, sv float64
		for _, e := range engines {
			s := get(m, "BenchmarkExecute/"+e+"/"+w.key+"/serial", 8)
			if s == nil {
				continue
			}
			if fv == 0 || s.nsOp < fv {
				fast, fv = e, s.nsOp
			}
			if s.nsOp > sv {
				slow, sv = e, s.nsOp
			}
		}
		if fast != "" && slow != "" {
			b.WriteString(fmt.Sprintf("- **%s**：最快 %s（%s），最慢 %s（%s），相差 %.1f 倍。\n",
				w.key, engineNames[fast], ns(fv), engineNames[slow], ns(sv), sv/fv))
		}
	}

	// WASM 固定开销
	if w8 := get(m, "BenchmarkExecute/wazero/page8/serial", 8); w8 != nil {
		if z8 := get(m, "BenchmarkExecute/wazy/page8/serial", 8); z8 != nil {
			b.WriteString(fmt.Sprintf("- **WASM 的固定成本**：page8 里 Wazero %s、Wazy %s，几乎全是「每次 Execute 新建模块实例」的成本；\n"+
				"  大页面（page256）与纯执行（pure256）能把它摊薄，所以 WASM 页面适合「一次渲染输出更多内容」，不适合大量极小页面。\n",
				ns(w8.nsOp), ns(z8.nsOp)))
		}
	}

	// 逐项成本对比（page256 相对 pure256 的增量）
	var ratios []string
	for _, e := range engines {
		s256 := get(m, "BenchmarkExecute/"+e+"/page256/serial", 8)
		sp := get(m, "BenchmarkExecute/"+e+"/pure256/serial", 8)
		if s256 == nil || sp == nil || sp.nsOp <= 0 {
			continue
		}
		ratios = append(ratios, fmt.Sprintf("%s %.2f×", engineNames[e], s256.nsOp/sp.nsOp))
	}
	if len(ratios) > 0 {
		b.WriteString(fmt.Sprintf("- **点对象桥的代价**（page256 / pure256）：%s。\n"+
			"  倍数越大，说明「逐项从点对象取值」越贵；Go 页面用类型断言、WASM 用扁平参数都能把它降到接近 1×。\n",
			strings.Join(ratios, "、")))
	}

	// 并行
	var parts []string
	for _, e := range engines {
		base := get(m, "BenchmarkExecute/"+e+"/page256/serial", 8)
		eight := get(m, "BenchmarkExecute/"+e+"/page256/parallel", 8)
		if base == nil || eight == nil || eight.nsOp <= 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %.1f×", engineNames[e], base.nsOp/eight.nsOp))
	}
	if len(parts) > 0 {
		b.WriteString(fmt.Sprintf("- **并行扩展**（page256，8 线程 / 串行）：%s。\n"+
			"  受物理核数（4 核 8 线程）与 GC 影响，实际到不了 8×；WASM 每请求新建实例，内存分配压力更大。\n",
			strings.Join(parts, "、")))
	}

	b.WriteString("- **选型**：只渲染模板 → `Template`；页面要写 Go → `Yaegi2`（比 `Yaegi` 快数倍，还能开安全模式）；\n")
	b.WriteString("  页面来自不可信来源 / 要多语言 → `Wazero` 或 `Wazy`（WASM），并接受每请求一次实例化的固定成本。\n")
}

// byteSize 格式化字节数。
func byteSize(v float64) string {
	switch {
	case v >= 1<<20:
		return fmt.Sprintf("%.1f MiB", v/(1<<20))
	case v >= 1<<10:
		return fmt.Sprintf("%.1f KiB", v/(1<<10))
	default:
		return fmt.Sprintf("%.0f B", v)
	}
}

// orUnknown 空字符串时返回占位符。
func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
