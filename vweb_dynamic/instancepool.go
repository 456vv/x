package vweb_dynamic

// instancepool.go —— WASM 模块实例的复用池（Wazero 与 Wazy 共用）。
//
// 为什么需要它：一次 Execute 的成本 = 实例化（新建线性内存 + TinyGo 运行时
// `_initialize` + wasip2 host） + 一次 guest 调用。前者实测 400 µs（Wazero）
// / 80 µs（Wazy），而一次「已实例化模块上的调用」只要 97 µs / 57 µs
// （见 docs/wasm-performance.md §1.3）。池化就是把前者摊掉。
//
// 为什么不用 sync.Pool：sync.Pool 会在 GC 时**静默丢弃**对象，被丢掉的
// 模块实例不会有人调用 Close——wasip2 host 的后台 goroutine、预打开的文件
// 描述符、512 KiB 线性内存就都泄漏了。这里用「有界空闲表 + 显式关闭」，
// 每一份实例的生命周期都有明确归属。
//
// 隔离边界（务必读）：
//   - 请求之间**完全隔离**的是宿主侧状态：句柄表（tf_* 的 scope）、root 对象、
//     最近一次错误，每个请求结束都会清（见 ExecuteContext 里的 defer）。
//   - **不隔离**的是 guest 自己的状态：package 级变量、TinyGo 堆、GC 水位。
//     页面必须是「点对象的纯函数」——渲染只依赖入参、不累积跨请求的状态。
//     这也是 ReuseInstances 默认关闭、需要显式打开的原因。

import (
	"context"
	"errors"
	"sync"
)

// errInstancePoolClosed 池已随 Parse/Close 换代，不再接受新请求。
var errInstancePoolClosed = errors.New("vweb_dynamic: wasm instance pool closed")

// closableModule 是 wazero / wazy 模块实例共有的最小能力集。
// 两个 api.Module 都满足它，所以池本身不需要区分后端。
type closableModule interface {
	IsClosed() bool
	Close(ctx context.Context) error
}

// wasmHost 是 internal/{wazero,wazy}/witgo.Host 的公共方法集。
type wasmHost interface {
	Call(ctx context.Context, funcName string, resultPtr any, params ...any) error
}

// wasmInstance 是一个「已经实例化 + 跑过 _initialize + 有 witgo host」的模块。
type wasmInstance struct {
	mod  closableModule
	host wasmHost
}

// instancePool 是某一代 runtime/compiled module 的空闲实例表。
//
// 生命周期与 T.pool 一致：Parse 换代时 closeAll 旧的，Close 时 closeAll 当前的。
// 一个实例同时只属于一个请求（acquire/release 配对），所以并发安全靠
// 「出池即独占」，不需要给 guest 调用加锁。
type instancePool struct {
	maxIdle int
	create  func(ctx context.Context) (*wasmInstance, error)
	drop    func(inst *wasmInstance)

	mu     sync.Mutex
	free   []*wasmInstance
	closed bool

	// 计数（仅供测试与调优观察，读取时持 mu）
	created int
	reused  int
	dropped int
}

// newInstancePool 创建实例池。maxIdle <= 0 时取默认值。
//
//	create 在池空时新建一个实例（必须已完成 _initialize 与 host 构造）；
//	drop   销毁一个实例（关闭模块 + 释放 host 缓存）。
func newInstancePool(maxIdle int, create func(context.Context) (*wasmInstance, error), drop func(*wasmInstance)) *instancePool {
	if maxIdle <= 0 {
		maxIdle = defaultMaxIdleInstances
	}
	return &instancePool{maxIdle: maxIdle, create: create, drop: drop}
}

// defaultMaxIdleInstances 是池里默认保留的空闲实例数：
// 够 8 个 goroutine 同时复用，又不至于常驻太多 512 KiB 的线性内存。
const defaultMaxIdleInstances = 8

// acquire 取一个可用实例：优先复用空闲的，必要时新建。
func (p *instancePool) acquire(ctx context.Context) (*wasmInstance, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, errInstancePoolClosed
		}
		n := len(p.free)
		if n == 0 {
			p.mu.Unlock()
			inst, err := p.create(ctx)
			if err != nil {
				return nil, err
			}
			p.mu.Lock()
			p.created++
			p.mu.Unlock()
			return inst, nil
		}
		inst := p.free[n-1]
		p.free[n-1] = nil
		p.free = p.free[:n-1]
		p.mu.Unlock()

		// 出池时再确认一次：guest 可能在上一次调用里把自己关了
		// （proc_exit / CloseOnContextDone 生效），这种实例不能复用。
		if inst == nil || inst.mod.IsClosed() {
			p.discard(inst)
			continue
		}
		p.mu.Lock()
		p.reused++
		p.mu.Unlock()
		return inst, nil
	}
}

// release 归还实例。ok=false（本次调用出错）或模块已关闭时直接销毁。
func (p *instancePool) release(inst *wasmInstance, ok bool) {
	if inst == nil {
		return
	}
	if !ok || inst.mod.IsClosed() {
		p.discard(inst)
		return
	}
	p.mu.Lock()
	if p.closed || len(p.free) >= p.maxIdle {
		p.mu.Unlock()
		p.discard(inst)
		return
	}
	p.free = append(p.free, inst)
	p.mu.Unlock()
}

// discard 销毁实例（在锁外做，避免 Close 阻塞时占着锁）。
func (p *instancePool) discard(inst *wasmInstance) {
	if inst == nil {
		return
	}
	p.mu.Lock()
	p.dropped++
	p.mu.Unlock()
	p.drop(inst)
}

// closeAll 关闭所有空闲实例并标记池失效；正在执行的实例由 release 自行销毁。
func (p *instancePool) closeAll() {
	p.mu.Lock()
	p.closed = true
	free := p.free
	p.free = nil
	p.mu.Unlock()

	for _, inst := range free {
		if inst == nil {
			continue
		}
		p.mu.Lock()
		p.dropped++
		p.mu.Unlock()
		p.drop(inst)
	}
}

// stats 返回池的计数快照（测试/调优用）。
type instancePoolStats struct {
	Created int // 新建过的实例数
	Reused  int // 从池里取到并复用的次数
	Dropped int // 销毁的实例数
	Idle    int // 当前空闲实例数
}

func (p *instancePool) stats() instancePoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return instancePoolStats{
		Created: p.created,
		Reused:  p.reused,
		Dropped: p.dropped,
		Idle:    len(p.free),
	}
}
