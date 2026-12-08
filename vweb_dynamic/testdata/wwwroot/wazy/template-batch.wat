;; template-batch.wat —— 组件形态的「批量取数」最小 guest（WAT 文本，便于审阅）
;;
;; 它实现 WIT world `template-batch`（见 wit/vweb-dynamic.wit）：
;;   import vweb:dynamic/env {
;;     tf-protocol-version, tf-root-json, tf-root-i64
;;   }
;;   export render:     func(root: u64) -> string   ;; tf-root-json 拿整段 JSON
;;   export render-i64: func(root: u64) -> string   ;; tf-root-i64 拿 list<s64>，原始字节
;;
;; 构建：
;;   wasm-tools component embed wit -w template-batch testdata/wwwroot/wazy/template-batch.wat -o embedded.wasm
;;   wasm-tools component new embedded.wasm -o testdata/wwwroot/wazy/template-batch.wasm
;;
;; Canonical ABI 要点：
;;   - 导入函数返回 string / list<s64> 时，核心函数多一个 retptr 形参，宿主把
;;     (ptr,len) 写在那里（len 对 list 是**元素个数**）；
;;   - 导出函数返回 string 时，核心函数返回 i32——指向 (ptr,len) 返回区的指针；
;;   - 宿主把字符串/列表降级进 guest 内存时会调 cabi_realloc，所以必须导出它。
(module
  ;; ---- 导入：vweb:dynamic/env ----
  (import "vweb:dynamic/env@0.1.0" "tf-protocol-version"
    (func $proto (result i32)))
  ;; tf-root-json(root: u64, path: string) -> string
  ;;   core 签名：(root, pathPtr, pathLen, retptr)
  (import "vweb:dynamic/env@0.1.0" "tf-root-json"
    (func $rootJSON (param i64 i32 i32 i32)))
  ;; tf-root-i64(root: u64, path: string) -> list<s64>
  ;;   core 签名：(root, pathPtr, pathLen, retptr)，retptr 上写 (dataPtr, count)
  (import "vweb:dynamic/env@0.1.0" "tf-root-i64"
    (func $rootI64 (param i64 i32 i32 i32)))

  ;; ---- 内存与数据 ----
  (memory (export "memory") 2) ;; 2 页：低 64KiB 给静态数据，堆从 64KiB 起
  (data (i32.const 0) "Items") ;; path = "Items"

  ;; 返回区布局（互不重叠）：
  ;;   [8]  = (ptr,len)   宿主写回的 retptr（两个导入共用，串行调用）
  ;;   [16] = render 的返回 (ptr,len)
  ;;   [24] = render-i64 的返回 (ptr,len)
  (global $heap (mut i32) (i32.const 65536))

  ;; ---- 入口 1：tf-root-json 拿整段 JSON ----
  (func (export "render") (param $root i64) (result i32)
    ;; 协议版本必须是 1，否则返回空串
    (if (i32.ne (call $proto) (i32.const 1))
      (then
        (i32.store (i32.const 16) (i32.const 0))
        (i32.store (i32.const 20) (i32.const 0))
        (return (i32.const 16))))
    (call $rootJSON (local.get $root) (i32.const 0) (i32.const 5) (i32.const 8))
    ;; 把宿主写回的 (ptr,len) 原样作为本函数的返回值
    (i32.store (i32.const 16) (i32.load (i32.const 8)))
    (i32.store (i32.const 20) (i32.load (i32.const 12)))
    (i32.const 16))

  ;; ---- 入口 2：tf-root-i64 拿 list<s64>，返回原始字节（len*8）----
  ;; 这样 Go 测试可以直接按小端 int64 解码，不需要在 WAT 里格式化数字。
  (func (export "render-i64") (param $root i64) (result i32)
    (if (i32.ne (call $proto) (i32.const 1))
      (then
        (i32.store (i32.const 24) (i32.const 0))
        (i32.store (i32.const 28) (i32.const 0))
        (return (i32.const 24))))
    (call $rootI64 (local.get $root) (i32.const 0) (i32.const 5) (i32.const 8))
    (i32.store (i32.const 24) (i32.load (i32.const 8)))
    (i32.store (i32.const 28)
      (i32.mul (i32.load (i32.const 12)) (i32.const 8)))
    (i32.const 24))

  ;; ---- cabi_realloc：只增不减的 bump 分配器 ----
  (func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
    (local $ptr i32)
    (local.set $ptr
      (i32.and
        (i32.add (global.get $heap) (i32.const 7))
        (i32.const -8)))
    (global.set $heap
      (i32.add (local.get $ptr) (local.get 3)))
    (local.get $ptr)))
