;; template.wat —— 组件形态的最小 guest（WAT 文本，便于审阅）
;;
;; 它实现 WIT world `template`：
;;   import vweb:dynamic/env  { tf-protocol-version, tf-root-get-path, tf-stringify }
;;   export render: func(root: u64) -> string
;;
;; 由 wasm-tools 转成真正的 component：
;;   wasm-tools component embed wit -w template testdata/wwwroot/wazy/template.wat -o embedded.wasm
;;   wasm-tools component new embedded.wasm -o testdata/wwwroot/wazy/template.wasm
;;
;; Canonical ABI 要点：
;;   - 返回 string（2 个扁平值）超出 MAX_FLAT_RESULTS=1 → 核心函数返回 i32 指针，
;;     指向 (ptr,len) 返回区；guest 自己拥有该缓冲，无需 post-return。
;;   - 导入的函数若返回 string，则调用方多传一个 retptr（见 tf-stringify）。
;;   - 宿主把字符串降级到 guest 内存时会调 cabi_realloc，所以必须导出它。
(module
  ;; ---- 导入：vweb:dynamic/env ----
  (import "vweb:dynamic/env@0.1.0" "tf-protocol-version"
    (func $proto (result i32)))
  (import "vweb:dynamic/env@0.1.0" "tf-root-get-path"
    (func $rootGetPath (param i64 i32 i32) (result i64)))
  (import "vweb:dynamic/env@0.1.0" "tf-stringify"
    (func $stringify (param i64 i32)))

  ;; ---- 内存与数据 ----
  (memory (export "memory") 2) ;; 2 页：低 64KiB 给静态数据，堆从 64KiB 起
  (data (i32.const 0) "Title")

  ;; (ptr,len) 返回区，固定放在 8
  ;;   [8]  = ptr
  ;;   [12] = len

  ;; cabi_realloc 的 bump 堆指针
  (global $heap (mut i32) (i32.const 65536))

  ;; ---- 入口：render(root) -> string ----
  (func (export "render") (param $root i64) (result i32)
    ;; 协议版本必须是 1，否则返回空串
    (if (i32.ne (call $proto) (i32.const 1))
      (then
        (i32.store (i32.const 8) (i32.const 0))
        (i32.store (i32.const 12) (i32.const 0))
        (return (i32.const 8))))
    ;; 没有 root：返回空串（宿主侧会走 TemplateFunc 的 core 形态）
    (if (i64.eqz (local.get $root))
      (then
        (i32.store (i32.const 8) (i32.const 0))
        (i32.store (i32.const 12) (i32.const 0))
        (return (i32.const 8))))
    ;; tf-stringify(tf-root-get-path(root, "Title"), retptr=8)
    (call $stringify
      (call $rootGetPath (local.get $root) (i32.const 0) (i32.const 5))
      (i32.const 8))
    ;; 返回区就在 8，直接把地址交给宿主
    (i32.const 8))

  ;; ---- cabi_realloc：只增不减的 bump 分配器 ----
  ;; 参数：old_ptr, old_size, align, new_size
  ;; 返回：按 8 字节对齐的新指针
  (func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
    (local $ptr i32)
    (local.set $ptr
      (i32.and
        (i32.add (global.get $heap) (i32.const 7))
        (i32.const -8)))
    (global.set $heap
      (i32.add (local.get $ptr) (local.get 3)))
    (local.get $ptr)))
