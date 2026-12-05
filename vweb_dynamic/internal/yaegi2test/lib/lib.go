// Package lib 是 vweb_dynamic 的测试用"第三方库"：它被编译进宿主，
// 页面只能通过原生符号表（Yaegi2.Native）使用它，磁盘上没有它的源码。
package lib

import (
	"errors"
	"strconv"
	"strings"
)

// Version 是包级常量：vm.Package 没有常量表，页面看不到它。
const Version = "lib-1.0"

// Debug 是包级变量，通过 vm.Package.Vars 提供给页面。
var Debug bool

// Config 同时有导出字段、未导出字段（保证字段下标一致）和切片字段。
type Config struct {
	Name   string
	Port   int
	hidden bool
	Tags   Tags
}

// Addr 是值接收者方法。
func (c Config) Addr() string { return c.Name + ":" + strconv.Itoa(c.Port) }

// SetName 是指针接收者方法。
func (c *Config) SetName(s string) { c.Name = s }

// Tags 是切片具名类型。
type Tags []string

// Join 是 Tags 的方法。
func (t Tags) Join(sep string) string { return strings.Join(t, sep) }

// Handler 是函数类型。
type Handler func(string) string

// Namer 是接口类型。
type Namer interface{ Name() string }

// Store 有未导出字段。
type Store struct{ items map[string]int }

// NewStore 返回一个新的 Store。
func NewStore() *Store { return &Store{items: map[string]int{}} }

// Put 写入一个键值。
func (s *Store) Put(k string, v int) { s.items[k] = v }

// Get 读取一个键值。
func (s *Store) Get(k string) int { return s.items[k] }

// Greet 返回 (string, error)。
func Greet(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty name")
	}
	return "hello " + name, nil
}

// Sum 是可变参数函数。
func Sum(nums ...int) int {
	n := 0
	for _, v := range nums {
		n += v
	}
	return n
}
