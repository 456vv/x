;; template-stdout.wat —— 组件形态里「向真实 stdout 写数据」的最小 guest
;;
;; 实现 WIT world `template-stdout`：
;;   import vweb:dynamic/env        { tf-protocol-version, tf-root-get-path, tf-stringify }
;;   import wasi:cli/stdout@0.2.12  { get-stdout }
;;   import wasi:io/streams@0.2.12  { [method]output-stream.blocking-write-and-flush }
;;   export render: func(root: u64) -> string
;;
;; 说明：版本 0.2.12 与 wit/deps 里的 wasi 包一致（WIT 解析要求精确匹配）。
;; 运行时（wazy 的组件 WASI）注册的是 @0.2.3，但按语义化版本兼容，实测可直接解析，
;; 无需 `--import-name` 改写。
;; 行为：把 root 的 Title 渲染成字符串后，**原样写到 stdout**，同时作为 body 返回。
;; 于是宿主侧可以断言：
;;   ComponentStdout 收到 "<Hello>"，且 out 也是 "<Hello>"。
;;
;; 构建（需要 wasm-tools；wit/deps 里已带 wasi 0.2.12 的 WIT）：
;;   wasm-tools component embed wit -w template-stdout testdata/wwwroot/wazy/template-stdout.wat -o embedded.wasm
;;   wasm-tools component new embedded.wasm -o testdata/wwwroot/wazy/template-stdout.wasm
;;
;; Canonical ABI 要点：
;;   - get-stdout: func() -> own<output-stream>            → core () -> i32（资源句柄）
;;   - [method]output-stream.blocking-write-and-flush
;;       (self: borrow<output-stream>, contents: list<u8>) -> result<_, stream-error>
;;     → core (i32 self, i32 ptr, i32 len, i32 retptr) -> ()
;;       结果 2 个扁平值（判别值 + 错误负载）超过 MAX_FLAT_RESULTS=1，走间接返回。
(module
  ;; ---- 导入：vweb:dynamic/env ----
  (import "vweb:dynamic/env@0.1.0" "tf-protocol-version"
    (func $proto (result i32)))
  (import "vweb:dynamic/env@0.1.0" "tf-root-get-path"
    (func $rootGetPath (param i64 i32 i32) (result i64)))
  (import "vweb:dynamic/env@0.1.0" "tf-stringify"
    (func $stringify (param i64 i32)))

  ;; ---- 导入：wasi:cli/stdout + wasi:io/streams ----
  (import "wasi:cli/stdout@0.2.12" "get-stdout"
    (func $getStdout (result i32)))
  (import "wasi:io/streams@0.2.12" "[method]output-stream.blocking-write-and-flush"
    (func $writeAndFlush (param i32 i32 i32 i32)))

  (memory (export "memory") 2)
  (data (i32.const 32) "Title")

  ;; [8] = (ptr,len) 返回区（render 的结果）
  ;; [24] = blocking-write-and-flush 的返回值区（判别值 + 负载）

  (global $heap (mut i32) (i32.const 65536))

  (func (export "render") (param $root i64) (result i32)
    ;; 协议版本必须为 1
    (if (i32.ne (call $proto) (i32.const 1))
      (then
        (i32.store (i32.const 8) (i32.const 0))
        (i32.store (i32.const 12) (i32.const 0))
        (return (i32.const 8))))
    ;; 没有 root：空串
    (if (i64.eqz (local.get $root))
      (then
        (i32.store (i32.const 8) (i32.const 0))
        (i32.store (i32.const 12) (i32.const 0))
        (return (i32.const 8))))

    ;; [8] = tf-stringify(tf-root-get-path(root, "Title"))
    (call $stringify
      (call $rootGetPath (local.get $root) (i32.const 32) (i32.const 5))
      (i32.const 8))

    ;; 把同一份字节写到 stdout：
    ;;   blocking-write-and-flush(get-stdout(), mem[8].ptr, mem[8].len, retptr=24)
    (call $writeAndFlush
      (call $getStdout)
      (i32.load (i32.const 8))
      (i32.load (i32.const 12))
      (i32.const 24))

    ;; 写失败（判别值 != 0）时返回空串，便于测试区分
    (if (i32.ne (i32.load8_u (i32.const 24)) (i32.const 0))
      (then
        (i32.store (i32.const 8) (i32.const 0))
        (i32.store (i32.const 12) (i32.const 0))))

    (i32.const 8))

  (func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
    (local $ptr i32)
    (local.set $ptr
      (i32.and
        (i32.add (global.get $heap) (i32.const 7))
        (i32.const -8)))
    (global.set $heap (i32.add (local.get $ptr) (local.get 3)))
    (local.get $ptr)))
