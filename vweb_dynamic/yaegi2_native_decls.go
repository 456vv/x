package vweb_dynamic

// 默认原生库（yaegi_lib 的 Symbols）的声明源码：用到哪个包生成哪个，进程级缓存。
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

	// yaegi2DefaultPlaceholders 收集默认库声明引用到、但不在默认库中又没有
	// 源码的第三方类型。按需渲染，不写盘。
	yaegi2DefaultPlaceholders = newYaegi2PlaceholderSet()

	// yaegi2DefaultDeclMu 保护 yaegi2DefaultDecls 的懒生成，并保证同一个包只
	// 生成一次、n.Table.Decls 只写一次。
	yaegi2DefaultDeclMu sync.Mutex
	yaegi2DefaultDecls  = map[string]string{} // import path -> 声明源码（失败时为空串）
)

// yaegi2DefaultDecl 返回默认原生库里 path 的声明源码，首次访问时生成并缓存。
// ok 为 false 表示 path 不属于默认原生库，或生成失败（原因已写日志）。
func yaegi2DefaultDecl(path string) (string, bool) {
	yaegi2DefaultDeclMu.Lock()
	src, cached := yaegi2DefaultDecls[path]
	var logs []string
	if !cached {
		src, logs = yaegi2GenDefaultDecl(path)
		yaegi2DefaultDecls[path] = src // 失败时存空串，不要每次载入都重试
	}
	yaegi2DefaultDeclMu.Unlock()

	// 日志放在锁外：写 stderr 可能很慢（例如 go test 的管道），不要堵住别的载入。
	for _, l := range logs {
		log.Printf("%s\n", l)
	}
	return src, src != ""
}

// yaegi2GenDefaultDecl 生成默认原生库里 path 的声明源码，并挂到原生表的
// Decls 上（Yaegi v2 在磁盘上找不到源码时用它兜底）。返回源码与日志行。
func yaegi2GenDefaultDecl(path string) (string, []string) {
	n := yaegi2DefaultNatives[path]
	if n == nil {
		return "", nil
	}
	name := n.Name
	if name == "" {
		name = yaegi2NativePkgName(n.Table)
	}
	src, warns, err := yaegi2GenNativeStubWith(n.Table, name, func(p string) bool {
		return yaegi2DefaultNatives[p] != nil || !yaegi2ThirdPartyPath(p)
	}, yaegi2DefaultPlaceholders)

	logs := make([]string, 0, len(warns)+1)
	if err == nil {
		// 同时挂到原生表的 Decls：Yaegi v2 在磁盘上找不到源码时用它兜底
		// （SourceProvider 是首选路径）。
		n.Table.Decls = src
	} else {
		logs = append(logs, "yaegi2: native "+path+": "+err.Error())
	}
	for _, w := range warns {
		logs = append(logs, "yaegi2: native "+path+": "+w)
	}
	return src, logs
}
