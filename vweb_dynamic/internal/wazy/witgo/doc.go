// Package witgo 是 Canonical ABI（组件模型）的宿主侧实现，
// 负责 Go 值与 guest 内存之间的扁平化 / 反扁平化、内存分配与调用封装。
//
// # 来源与同步约定
//
// 本包是 github.com/456vv/x/vweb_dynamic/internal/wazero/witgo 的**移植副本**，
// 只为 github.com/samyfodil/wazy 运行时服务（wazero 与 wazy 的 api 形状一致但类型不同，
// 无法共用同一份代码）。移植时只做了两类替换：
//
//	github.com/tetratelabs/wazero                    -> github.com/samyfodil/wazy
//	wazero.HostModuleBuilder                         -> wazy.HostModuleBuilder
//
// 另外 export.go 因 wazy 删除了 HostFunctionBuilder.WithFunc，
// 改为通过 WithGoModuleFunction + 反射适配（见 Exporter.Export）。
//
// 修改 internal/wazero/witgo 时**必须同步本包**，反之亦然。校验方法（PowerShell）：
//
//	# 逐文件比对，差异应只有上面两类替换
//	(Get-ChildItem internal\wazero\witgo -Filter *.go | ? Name -notlike '*_test.go') | % {
//	    $a = (Get-Content $_.FullName -Raw).Replace("`r`n","`n")
//	    $b = (Get-Content (Join-Path internal\wazy\witgo $_.Name) -Raw).Replace("`r`n","`n")
//	    $b = $b.Replace('github.com/samyfodil/wazy','github.com/tetratelabs/wazero')
//	    $b = $b.Replace('wazy.HostModuleBuilder','wazero.HostModuleBuilder')
//	    if ($a -ne $b) { "DIFF: $($_.Name)" }
//	}
//
// 除了上述差异，alloc / codec / flatten / lift / lower / layout / resource /
// types / unflatten / unflatten_utils / helper / witgo 这些文件与 wazero 版
// 逐字节相同（含注释）。
package witgo
