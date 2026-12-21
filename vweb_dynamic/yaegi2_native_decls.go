package vweb_dynamic

// 默认原生库（yaegi_lib 的 Symbols）的声明源码：用到哪个包生成哪个，进程级缓存。
//
// 这些声明以前是构建期用 cmd/yaegi2declgen 写进 yaegi2_native_decls_gen.go 的
// map 字面量（约 45KB）。现在改成运行期生成，理由：
//
//   - 不会有"陈旧的声明桩"：升级 vbody / vweb / vmap 之后忘了重新生成时，
//     声明桩与原生类型的字段下标错位，VM 按下标取字段会静默读到别的值
//     （不是报错）；
//   - 不再需要 go generate，仓库里少一个 45KB 的生成文件；
//   - 不带 yaegi_lib 标签构建时 defaultNativeLib 为空，那块数据完全用不上，
//     现在也不会再编进二进制。
//
// 按包懒生成：一个页面的 import 闭包通常只用到 2~3 个原生包，而默认库有 23 个。
// 全量生成一次本机实测约 40ms，按包生成一个约 1~2ms，只付实际 import 到的部分。
//
// 生成结果只依赖符号表：available 只认默认库里的包（和标准库），其余第三方类型
// 一律给最小占位声明，不看站点 GoPath。所以同一份声明可以跨实例、跨站点共用，
// 缓存不需要按 GoPath 分桶。
//
// 声明里引用到的第三方类型（例如 vweb 的 autocert.Manager）在 GoPath 下没有
// 源码时，用最小占位声明兜底；它们也按需渲染，见 yaegi2DefaultPlaceholders。

import (
	"log"
	"sync"
)

var (
	// yaegi2DefaultNatives 是默认原生库的包（import path -> 声明）。
	yaegi2DefaultNatives = func() map[string]*Yaegi2Native {
		m := make(map[string]*Yaegi2Native, len(defaultNativeLib))
		for _, n := range defaultNativeLib {
			if n != nil && n.Table != nil && n.Table.Path != "" {
				m[n.Table.Path] = n
			}
		}
		return m
	}()

	// yaegi2DefaultDeclPaths 是默认原生库的全部 import path。生成声明时只认
	// 这些包，生成结果才与站点 GoPath 无关。
	yaegi2DefaultDeclPaths = func() map[string]bool {
		m := make(map[string]bool, len(yaegi2DefaultNatives))
		for path := range yaegi2DefaultNatives {
			m[path] = true
		}
		return m
	}()

	// yaegi2DefaultPlaceholders 收集默认库声明引用到、但不在默认库中又没有
	// 源码的第三方类型。按需渲染，不写盘。
	yaegi2DefaultPlaceholders = newYaegi2PlaceholderSet()

	// yaegi2DefaultDeclMu 保护 yaegi2DefaultDecls 的懒生成，并保证同一个包只
	// 生成一次、p.Decls 只写一次。
	yaegi2DefaultDeclMu sync.Mutex
	yaegi2DefaultDecls  = map[string]string{} // import path -> 声明源码
)

// yaegi2DefaultDecl 返回默认原生库里 path 的声明源码，首次访问时生成并缓存。
// ok 为 false 表示 path 不属于默认原生库，或生成失败（原因已写日志）。
func yaegi2DefaultDecl(path string) (string, bool) {
	yaegi2DefaultDeclMu.Lock()
	if src, cached := yaegi2DefaultDecls[path]; cached {
		yaegi2DefaultDeclMu.Unlock()
		return src, src != ""
	}
	n := yaegi2DefaultNatives[path]
	if n == nil {
		yaegi2DefaultDeclMu.Unlock()
		return "", false
	}
	name := n.Name
	if name == "" {
		name = yaegi2NativePkgName(n.Table)
	}
	src, warns, err := yaegi2GenNativeStubWith(n.Table, name, func(p string) bool {
		return yaegi2DefaultDeclPaths[p] || !yaegi2ThirdPartyPath(p)
	}, yaegi2DefaultPlaceholders)
	if err == nil {
		// 同时挂到原生表的 Decls：Yaegi v2 在磁盘上找不到源码时用它兜底
		// （SourceProvider 是首选路径）。
		n.Table.Decls = src
	}
	yaegi2DefaultDecls[path] = src // 失败时存空串，不要每次载入都重试
	yaegi2DefaultDeclMu.Unlock()

	// 日志放在锁外：写 stderr 可能很慢（例如 go test 的管道），不要堵住别的载入。
	for _, w := range warns {
		log.Printf("yaegi2: native %s: %s\n", path, w)
	}
	if err != nil {
		log.Printf("yaegi2: native %s: %v\n", path, err)
		return "", false
	}
	return src, true
}
