// Package wasip2 把 WASI 0.2（wasi:io / clocks / random / filesystem /
// sockets / tls / http）实现为**核心模块**的 host 导入，
// 使得 core WASM 形态的 guest（如 tinygo build -target=wasip2 的产物）
// 可以在纯 core 运行时里运行。
//
// # 来源与同步约定
//
// 本包及其子目录（clocks、filesystem、http、io、random、sockets、tls）
// 以及姊妹目录 internal/wazy/manager（filesystem、http、io、sockets、tls）
// 都是 internal/wazero 下同名包的**移植副本**，只为
// github.com/samyfodil/wazy 运行时服务（wazero 与 wazy 的 api 形状一致但
// 类型不同，无法共用同一份代码）。移植时只做了三类替换：
//
//	github.com/456vv/x/vweb_dynamic/internal/wazero -> .../internal/wazy
//	github.com/tetratelabs/wazero                  -> github.com/samyfodil/wazy
//	wazero.                                          -> wazy.
//
// 除上述替换外，96 个文件与 wazero 版逐字节相同（含注释）。
// 修改 internal/wazero/wasip2 或 internal/wazero/manager 时**必须同步本包**，
// 反之亦然。
//
// 例外：本包下的 cli/（wasi:cli 最小实现）是**新增代码**，不是移植副本——
// 上游 internal/wazero/wasip2 原本没有 wasi:cli，而真实 TinyGo wasip2 产物
// 会导入它（environment/exit/std{in,out,err}/terminal-*），因此两棵树里
// 都补了同一份实现（镜像关系，仍需保持同步）。
//
// 注意：wazy 自带的 github.com/samyfodil/wazy/imports/wasip2 走的是
// **组件模型**（component.Instantiate + WithWASI），服务的是真正的
// .wasm component；与本包（core 模块导入）是两套机制，不能互相替代。
package wasip2
