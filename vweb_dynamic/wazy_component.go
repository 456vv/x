package vweb_dynamic

// 本文件是 Wazy 的 **组件（component）形态**：检测二进制、保存、按需实例化并调用入口。
//
// 与 core module 形态并存：
//   - 二进制 magic 是 \0asm 0d 00 01 00 → 组件，走这里（component.Instantiate）；
//   - 否则走 wazy.go 里原有的 core 路径（CompiledModule + env host module + witgo）。
//
// 差异（仅组件形态）：
//   - 入口签名由 WIT 决定（见 wit/vweb-dynamic.wit），默认 "render"；
//   - 返回值是组件值（string/[]byte 直接写 out），不再有 (ptr,len) 描述符；
//   - RootAsFirstArg=true 时 in[0] 被 box 成 root 句柄，并作为**第一个参数**传给
//     world `template` 的 render(root: u64)；否则不传参数（对应 world `template-noarg`）。
//   - 多入口：Execute 的名字必须是 InstanceExports() 里的导出；接口导出用
//     "iface@version#member" 形式（与 wazy 的 Call 一致）。名字写错会返回
//     包含可用导出列表的错误。
//
// 注意：组件只有 wazy 支持；Wazero 会在 parse 阶段直接报错（wazero 无组件模型）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/samyfodil/wazy"
	"github.com/samyfodil/wazy/component"
	waziwasi "github.com/samyfodil/wazy/imports/wasip2"
)

// componentMagic 是 component 的版本头（\0asm 之后的 4 字节）。
// core module 是 01 00 00 00，component 是 0d 00 01 00（layer 1）。
var componentMagic = [8]byte{0x00, 0x61, 0x73, 0x6D, 0x0D, 0x00, 0x01, 0x00}

// componentDefaultEntry 是组件形态的默认入口名（WIT world 里 export render）。
const componentDefaultEntry = "render"

// isComponentBin 判断二进制是否为 WebAssembly 组件。
func isComponentBin(b []byte) bool {
	if len(b) < len(componentMagic) {
		return false
	}
	for i := range componentMagic {
		if b[i] != componentMagic[i] {
			return false
		}
	}
	return true
}

// componentWASIConfig 由 Wazy 的组件字段生成 WASIConfig。
// 零值语义：stdio 丢弃、env/args 空、FS 挂 rootPath（若有）、不启用 http。
func (T *Wazy) componentWASIConfig() waziwasi.WASIConfig {
	cfg := waziwasi.WASIConfig{
		Stdout:     T.ComponentStdout,
		Stderr:     T.ComponentStderr,
		Stdin:      T.ComponentStdin,
		Env:        T.ComponentEnv,
		Args:       T.ComponentArgs,
		EnableHTTP: T.ComponentHTTP,
	}
	if cfg.Stdout == nil {
		cfg.Stdout = io.Discard
	}
	if cfg.Stderr == nil {
		cfg.Stderr = io.Discard
	}
	if T.ComponentFS != nil {
		cfg.FS = T.ComponentFS
	} else if T.rootPath != "" {
		// 与 core 形态一致：rootPath 挂到 guest 的 "/"
		cfg.FS = wazy.NewFSConfig().WithDirMount(T.rootPath, "/")
	}
	return cfg
}

// componentCallOptions 组装一次组件实例化所需的全部 Option。
func (T *Wazy) componentCallOptions(call *componentCallCtx) []component.Option {
	opts := make([]component.Option, 0, 4+len(T.ComponentArgs))
	opts = append(opts, waziwasi.WithWASI(T.componentWASIConfig())...)
	if T.componentCache != nil {
		opts = append(opts, component.WithCompileCache(T.componentCache))
	}
	opts = append(opts, componentEnvOptions(call)...)
	return opts
}

// componentExportError 生成「入口名不存在」的错误，并尽量列出可用导出。
//
// 注意：wazy 的 InstanceExports() 只包含**接口/实例**导出（如
// "wasi:cli/run@0.2.3"）；WIT world 里的顶层函数导出（如 "render"）不在其中，
// 因此这里对空列表给出默认入口提示。
func componentExportError(entry string, exports []string) error {
	list := append([]string(nil), exports...)
	sort.Strings(list)
	if len(list) == 0 {
		return fmt.Errorf("component 没有导出入口 %q；"+
			"顶层函数导出请与 guest 的 WIT world 一致（本仓库约定默认入口 %q）；"+
			"接口导出请写成 \"iface@version#member\"", entry, componentDefaultEntry)
	}
	return fmt.Errorf("component 没有导出入口 %q；可用接口导出：%v"+
		"（顶层函数导出请与 guest 的 WIT world 一致；接口导出请写成 \"iface@version#member\"）", entry, list)
}

// checkComponentExport 用 InstanceExports() 预检入口名。
// exports 为空时无法判断（见 componentExportError 注释），返回 nil 交给实际调用。
func checkComponentExport(entry string, exports []string) error {
	if len(exports) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(exports))
	for _, e := range exports {
		set[e] = struct{}{}
	}
	if _, ok := set[entry]; ok {
		return nil
	}
	if i := strings.IndexByte(entry, '#'); i > 0 {
		if _, ok := set[entry[:i]]; ok {
			return nil
		}
	}
	return componentExportError(entry, exports)
}

// componentExports 汇总一个实例可见的导出名：顶层导出（读二进制）+ 接口导出。
func (T *Wazy) componentExports(inst *component.Instance) []string {
	set := make(map[string]struct{})
	for _, n := range componentTopExports(T.componentBytes) {
		set[n] = struct{}{}
	}
	for _, n := range inst.InstanceExports() {
		set[n] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ComponentInstanceExports 返回组件的**全部**导出名（排序去重）。
//
// 组成：
//   - 组件二进制 export 段的顶层导出（如 "render"）——wazy 的 InstanceExports()
//     不覆盖这一类，所以这里自己读一段最小的组件二进制；
//   - wazy InstanceExports() 提供的接口导出（如 "wasi:cli/run@0.2.3"）。
//
// 注意：会真实实例化一次组件（执行 guest 初始化代码，可能读文件/打印），
// 仅建议用于调试、工具与错误提示。
func (T *Wazy) ComponentInstanceExports(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	T.mu.RLock()
	defer T.mu.RUnlock()
	if T.runtime == nil || len(T.componentBytes) == 0 {
		return nil, errTemplateNotParse
	}

	call := newComponentCallCtx()
	defer call.release()

	inst, err := component.Instantiate(ctx, T.runtime, T.componentBytes, T.componentCallOptions(call)...)
	if err != nil {
		return nil, fmt.Errorf("instantiate component: %w", err)
	}
	defer inst.Close(context.Background())

	set := make(map[string]struct{})
	for _, n := range componentTopExports(T.componentBytes) {
		set[n] = struct{}{}
	}
	for _, n := range inst.InstanceExports() {
		set[n] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

// componentTopExports 读取组件二进制 export 段里的顶层导出名。
//
// 只实现到够用的程度：组件二进制格式的 section 遍历 + export 段解析；
// 遇到无法识别的 kind 就停止并返回已解析到的名字（调用方还会用
// InstanceExports() 兜底），因此不会因为格式演进把错误放大。
func componentTopExports(bin []byte) []string {
	if !isComponentBin(bin) {
		return nil
	}
	var names []string
	b := bin[8:] // 跳过 magic + version
	for len(b) > 0 {
		id := b[0]
		b = b[1:]
		size, n, ok := readU32LEB(b)
		if !ok || int(size) > len(b)-n {
			return names
		}
		body := b[n : n+int(size)]
		b = b[n+int(size):]
		if id != 11 { // 11 = component export section
			continue
		}
		count, n2, ok := readU32LEB(body)
		if !ok {
			return names
		}
		body = body[n2:]
		for i := uint32(0); i < count; i++ {
			name, kind, rest, ok := readComponentExport(body)
			if !ok {
				return names
			}
			body = rest
			switch kind {
			case 0x01: // func
				names = append(names, name)
			case 0x05: // instance（接口导出）：名字形如 "wasi:cli/run@0.2.3"
				names = append(names, name)
			default:
				// 其它 kind（core module / value / type / component）不需要，
				// 但为了不误解析后续条目，这里保守停止。
				return names
			}
		}
	}
	return names
}

// readComponentExport 解析一条组件 export：
//
//	name  := 0x00 <len:leb> <bytes>      （extern name 的 discriminator 假定为 0）
//	kind  := u8
//	index := u32 LEB
//	func/instance 之后可选 ty: 0x00 | 0x01 <u32 LEB>
func readComponentExport(b []byte) (name string, kind byte, rest []byte, ok bool) {
	if len(b) == 0 || b[0] != 0x00 { // 只处理普通名字，接口名形式直接放弃
		return "", 0, nil, false
	}
	b = b[1:]
	ln, n, ok := readU32LEB(b)
	if !ok || int(ln) > len(b)-n {
		return "", 0, nil, false
	}
	name = string(b[n : n+int(ln)])
	b = b[n+int(ln):]
	if len(b) < 1 {
		return "", 0, nil, false
	}
	kind = b[0]
	b = b[1:]
	_, n, ok = readU32LEB(b) // index
	if !ok {
		return "", 0, nil, false
	}
	b = b[n:]
	if kind == 0x01 || kind == 0x05 { // func / instance 带 ty:option
		if len(b) < 1 {
			return "", 0, nil, false
		}
		if b[0] == 0x01 {
			if _, n, ok = readU32LEB(b[1:]); !ok {
				return "", 0, nil, false
			}
			b = b[1+n:]
		} else {
			b = b[1:]
		}
	}
	return name, kind, b, true
}

// readU32LEB 读取一个 LEB128 无符号整数。
func readU32LEB(b []byte) (val uint32, n int, ok bool) {
	var shift uint
	for n < len(b) {
		c := b[n]
		n++
		val |= uint32(c&0x7f) << shift
		if c&0x80 == 0 {
			return val, n, true
		}
		shift += 7
		if shift >= 35 {
			return 0, 0, false
		}
	}
	return 0, 0, false
}

// executeComponent 实例化组件并调用入口，把结果写进 out。
// 调用方（ExecuteContext）已持有读锁。
func (T *Wazy) executeComponent(ctx context.Context, name string, out io.Writer, in ...any) error {
	if T.runtime == nil || len(T.componentBytes) == 0 {
		return errTemplateNotParse
	}

	call := newComponentCallCtx()
	defer call.release()

	inst, err := component.Instantiate(ctx, T.runtime, T.componentBytes, T.componentCallOptions(call)...)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("instantiate component cancelled: %w", ctxErr)
		}
		return fmt.Errorf("instantiate component: %w", err)
	}
	defer inst.Close(context.Background())

	// CloseOnContextDone：取消即关闭实例（对齐 wazero 的 WithCloseOnContextDone 语义）。
	if T.CloseOnContextDone {
		stop := context.AfterFunc(ctx, func() {
			_ = inst.Close(context.Background())
		})
		defer stop()
	}

	entry := name
	if entry == "" {
		entry = componentDefaultEntry
	}
	// 入口校验：顶层函数导出（componentTopExports）与接口导出（InstanceExports）
	// 都会参与，名字写错时给出可用列表，而不是把 wazy 的底层错误抛给调用方。
	exports := T.componentExports(inst)
	if err := checkComponentExport(entry, exports); err != nil {
		return err
	}

	// 参数：RootAsFirstArg=true 时 in[0] 只作 root，并以 u64 句柄的形式作为第一个参数；
	// 其余 in 原样作为组件值传递（string/uint32/int64/... 由 Canonical ABI 决定）。
	args := make([]component.Value, 0, len(in))
	if T.RootAsFirstArg && len(in) > 0 {
		if in[0] != nil {
			call.root = call.table.put(in[0])
		}
		args = append(args, call.root)
		if len(in) > 1 {
			args = append(args, in[1:]...)
		}
	} else {
		args = append(args, in...)
	}

	vals, err := inst.Call(ctx, entry, args...)
	if err != nil && T.RootAsFirstArg && strings.Contains(err.Error(), "parameter(s)") {
		// 兼容两个 WIT world 的参数个数差异：
		//   template       render(root: u64) -> string   （1 个参数）
		//   template-noarg render() -> string            （0 个参数）
		// 只在「参数个数不匹配」时重试一次，真正的 guest 错误不会被掩盖。
		var alt []component.Value
		if len(args) == 0 {
			alt = []component.Value{uint64(0)}
		} else if len(args) == 1 && componentU64(args[0]) == 0 {
			alt = nil
		}
		if alt != nil || len(args) == 1 {
			vals, err = inst.Call(ctx, entry, alt...)
		}
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("call component export %q cancelled: %w", entry, ctxErr)
		}
		// InstanceExports() 只覆盖接口导出；顶层函数导出写错时靠这里兜底，
		// 把 wazy 的 "export %q not found" 换成本仓库的统一措辞。
		if strings.Contains(err.Error(), "not found") {
			return fmt.Errorf("%w (wazy: %v)", componentExportError(entry, exports), err)
		}
		return fmt.Errorf("call component export %q: %w", entry, err)
	}

	if len(vals) == 0 || vals[0] == nil {
		return nil
	}
	switch v := vals[0].(type) {
	case string:
		if v == "" {
			return nil
		}
		if _, werr := io.WriteString(out, v); werr != nil {
			return fmt.Errorf("write body: %w", werr)
		}
	case []byte:
		if len(v) == 0 {
			return nil
		}
		if _, werr := out.Write(v); werr != nil {
			return fmt.Errorf("write body: %w", werr)
		}
	default:
		// 非字符串返回（如 u32）按文本写出，便于调试；模板入口应返回 string。
		if _, werr := fmt.Fprint(out, v); werr != nil {
			return fmt.Errorf("write body: %w", werr)
		}
	}
	return nil
}

// errComponentUnsupported 由 Wazero 在遇到组件二进制时返回。
var errComponentUnsupported = errors.New(
	"wazero 不支持 WebAssembly 组件模型（component）：请改用 Wazy，或把 guest 编成 core module（wasip1 / wasip2-core）")
