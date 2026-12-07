package wasi_cli

import (
	"github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2"
	v0_2 "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/cli/v0_2"
)

// Module 返回一个已配置的 wasi:cli 模块选项。
//
// 注意：这里只实现到「能让真实 wasip2 guest（如 TinyGo -target=wasip2）实例化并跑起来」
// 所需的最小集合：
//   - environment.get-environment / get-arguments 返回空列表；
//   - exit / exit-with-code 以 trap 形式终止调用；
//   - stdin/stdout/stderr.get-* 返回丢弃流（stdout/stderr 写入 io.Discard，
//     与 ModuleConfig.WithStdout/WithStderr 的默认行为一致）；
//   - terminal-* 一律返回 none。
func Module(version string) wasip2.ModuleOption {
	return func(h *wasip2.Host) {
		switch version {
		case "0.2", "0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7",
			"0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12":
		default:
			return
		}
		h.AddImplementation(v0_2.NewEnvironment())
		h.AddImplementation(v0_2.NewExit())
		h.AddImplementation(v0_2.NewStdin(h.StreamManager()))
		h.AddImplementation(v0_2.NewStdout(h.StreamManager()))
		h.AddImplementation(v0_2.NewStderr(h.StreamManager()))
		h.AddImplementation(v0_2.NewTerminalInput())
		h.AddImplementation(v0_2.NewTerminalOutput())
		h.AddImplementation(v0_2.NewTerminalStdin())
		h.AddImplementation(v0_2.NewTerminalStdout())
		h.AddImplementation(v0_2.NewTerminalStderr())
	}
}
