package vm

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestSourceProviderAndDecls 验证两种无磁盘源码的原生包类型检查路径：
// Options.SourceProvider（优先）和 Package.Decls（磁盘缺失时回退）。
func TestSourceProviderAndDecls(t *testing.T) {
	RegisterNativePackage(&Package{
		Path:  "example.com/declonly",
		Funcs: map[string]reflect.Value{"Foo": reflect.ValueOf(func() string { return "decl" })},
		Decls: "package declonly\n\nfunc Foo() string\n",
	})
	RegisterNativePackage(&Package{
		Path:  "example.com/virtual",
		Funcs: map[string]reflect.Value{"Bar": reflect.ValueOf(func() string { return "virt" })},
	})

	root := t.TempDir()
	pageDir := filepath.Join(root, "src", "vweb_dynamic", "pages", "sptest")
	if err := os.MkdirAll(pageDir, 0o777); err != nil {
		t.Fatal(err)
	}
	const page = `package page

import (
	"example.com/declonly"
	"example.com/virtual"
)

func Main() string { return declonly.Foo() + "-" + virtual.Bar() }
`
	if err := os.WriteFile(filepath.Join(pageDir, "page.go"), []byte(page), 0o666); err != nil {
		t.Fatal(err)
	}

	opts := Options{
		Dir:                         pageDir,
		Root:                        filepath.Join(root, "src"),
		GoPath:                      root,
		Modes:                       map[string]Mode{"example.com/declonly": ModeNative, "example.com/virtual": ModeNative},
		Unrestricted:                true,
		RealProcess:                 true,
		IgnoreSoftErrors:            true,
		IgnoreUnusedExprs:           true,
		IgnoreDuplicateDecls:        true,
		IgnoreInconsistentVendoring: true,
		SourceProvider: func(importPath string) (string, []byte, bool) {
			if importPath == "example.com/virtual" {
				return "", []byte("package virtual\n\nfunc Bar() string\n"), true
			}
			return "", nil, false
		},
	}
	p, err := Load(opts, "vweb_dynamic/pages/sptest")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer p.Close()
	res, err := p.Call(context.Background(), "Main")
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("results = %d, want 1", len(res))
	}
	got, err := res[0].Interface()
	if err != nil {
		t.Fatal(err)
	}
	if got != "decl-virt" {
		t.Fatalf("got %v, want decl-virt", got)
	}
}
