package wasi_clocks

import (
	"github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2"
	v0_2 "github.com/456vv/x/vweb_dynamic/internal/wazero/wasip2/clocks/v0_2"
)

// Module 返回一个配置好的 wasi:clocks 模块选项。
func Module(version string) wasip2.ModuleOption {
	return func(h *wasip2.Host) {
		var monotonicClockImpl, wallClockImpl wasip2.Implementation

		switch version {
		case "0.2.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6", "0.2.7", "0.2.8", "0.2.9", "0.2.10", "0.2.11", "0.2.12":
			monotonicClockImpl = v0_2.NewMonotonicClock()
			wallClockImpl = v0_2.NewWallClock()
		default:
			return
		}
		h.AddImplementation(monotonicClockImpl)
		h.AddImplementation(wallClockImpl)
	}
}
