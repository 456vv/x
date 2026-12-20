// export by github.com/goplus/ixgo/cmd/qexp

//go:build igop_lib
// +build igop_lib

package vweb

import (
	q "github.com/456vv/vweb/v3"

	"go/constant"
	"reflect"

	"github.com/goplus/ixgo"
)

func init() {
	ixgo.RegisterPackage(&ixgo.Package{
		Name: "vweb",
		Path: "github.com/456vv/vweb/v3",
		Deps: map[string]string{
			"bufio":                                  "bufio",
			"bytes":                                  "bytes",
			"context":                                "context",
			"crypto/rand":                            "rand",
			"crypto/tls":                             "tls",
			"crypto/x509":                            "x509",
			"encoding/hex":                           "hex",
			"errors":                                 "errors",
			"fmt":                                    "fmt",
			"github.com/456vv/vconnpool/v3":          "vconnpool",
			"github.com/456vv/vmap/v2":               "vmap",
			"github.com/456vv/vweb/v3/acme":          "acme",
			"github.com/456vv/vweb/v3/acme/autocert": "autocert",
			"github.com/456vv/vweb/v3/internal/symlink": "symlink",
			"github.com/456vv/vweb/v3/proxy":            "proxy",
			"github.com/ugorji/go/codec":                "codec",
			"golang.org/x/net/http/httpguts":            "httpguts",
			"io":                                        "io",
			"io/fs":                                     "fs",
			"log":                                       "log",
			"maps":                                      "maps",
			"mime":                                      "mime",
			"mime/multipart":                            "multipart",
			"net":                                       "net",
			"net/http":                                  "http",
			"net/rpc":                                   "rpc",
			"net/textproto":                             "textproto",
			"net/url":                                   "url",
			"os":                                        "os",
			"path":                                      "path",
			"path/filepath":                             "filepath",
			"reflect":                                   "reflect",
			"regexp":                                    "regexp",
			"runtime":                                   "runtime",
			"slices":                                    "slices",
			"sort":                                      "sort",
			"strconv":                                   "strconv",
			"strings":                                   "strings",
			"sync":                                      "sync",
			"sync/atomic":                               "atomic",
			"time":                                      "time",
			"unicode":                                   "unicode",
			"unicode/utf8":                              "utf8",
		},
		Interfaces: map[string]reflect.Type{
			"Cookier":          reflect.TypeOf((*q.Cookier)(nil)).Elem(),
			"DotContexter":     reflect.TypeOf((*q.DotContexter)(nil)).Elem(),
			"Doter":            reflect.TypeOf((*q.Doter)(nil)).Elem(),
			"DynamicTemplater": reflect.TypeOf((*q.DynamicTemplater)(nil)).Elem(),
			"Globaler":         reflect.TypeOf((*q.Globaler)(nil)).Elem(),
			"HandleRouter":     reflect.TypeOf((*q.HandleRouter)(nil)).Elem(),
			"PluginHTTP":       reflect.TypeOf((*q.PluginHTTP)(nil)).Elem(),
			"PluginRPC":        reflect.TypeOf((*q.PluginRPC)(nil)).Elem(),
			"Pluginer":         reflect.TypeOf((*q.Pluginer)(nil)).Elem(),
			"Responser":        reflect.TypeOf((*q.Responser)(nil)).Elem(),
			"Router":           reflect.TypeOf((*q.Router)(nil)).Elem(),
			"Sessioner":        reflect.TypeOf((*q.Sessioner)(nil)).Elem(),
			"StaticStorager":   reflect.TypeOf((*q.StaticStorager)(nil)).Elem(),
		},
		NamedTypes: map[string]reflect.Type{
			"Cookie":               reflect.TypeOf((*q.Cookie)(nil)).Elem(),
			"Dot":                  reflect.TypeOf((*q.Dot)(nil)).Elem(),
			"DynamicTemplateFunc":  reflect.TypeOf((*q.DynamicTemplateFunc)(nil)).Elem(),
			"ExecCall":             reflect.TypeOf((*q.ExecCall)(nil)).Elem(),
			"ExitCall":             reflect.TypeOf((*q.ExitCall)(nil)).Elem(),
			"Forward":              reflect.TypeOf((*q.Forward)(nil)).Elem(),
			"ForwardRewriter":      reflect.TypeOf((*q.ForwardRewriter)(nil)).Elem(),
			"Global":               reflect.TypeOf((*q.Global)(nil)).Elem(),
			"HandleFunc":           reflect.TypeOf((*q.HandleFunc)(nil)).Elem(),
			"PluginHTTPClient":     reflect.TypeOf((*q.PluginHTTPClient)(nil)).Elem(),
			"PluginRPCClient":      reflect.TypeOf((*q.PluginRPCClient)(nil)).Elem(),
			"PluginType":           reflect.TypeOf((*q.PluginType)(nil)).Elem(),
			"Route":                reflect.TypeOf((*q.Route)(nil)).Elem(),
			"ServerHandlerDynamic": reflect.TypeOf((*q.ServerHandlerDynamic)(nil)).Elem(),
			"ServerHandlerStatic":  reflect.TypeOf((*q.ServerHandlerStatic)(nil)).Elem(),
			"Session":              reflect.TypeOf((*q.Session)(nil)).Elem(),
			"Sessions":             reflect.TypeOf((*q.Sessions)(nil)).Elem(),
			"Site":                 reflect.TypeOf((*q.Site)(nil)).Elem(),
			"SiteMan":              reflect.TypeOf((*q.SiteMan)(nil)).Elem(),
			"SitePool":             reflect.TypeOf((*q.SitePool)(nil)).Elem(),
		},
		AliasTypes: map[string]reflect.Type{},
		Vars: map[string]reflect.Value{
			"ConnContextKey":      reflect.ValueOf(&q.ConnContextKey),
			"ListenerContextKey":  reflect.ValueOf(&q.ListenerContextKey),
			"ModuleContextKey":    reflect.ValueOf(&q.ModuleContextKey),
			"PluginContextKey":    reflect.ValueOf(&q.PluginContextKey),
			"RouterContextKey":    reflect.ValueOf(&q.RouterContextKey),
			"SiteContextKey":      reflect.ValueOf(&q.SiteContextKey),
			"URLParamsContextKey": reflect.ValueOf(&q.URLParamsContextKey),
		},
		Funcs: map[string]reflect.Value{
			"AddSalt":              reflect.ValueOf(q.AddSalt),
			"AutoCert":             reflect.ValueOf(q.AutoCert),
			"ExecFunc":             reflect.ValueOf(q.ExecFunc),
			"ForMethod":            reflect.ValueOf(q.ForMethod),
			"ForType":              reflect.ValueOf(q.ForType),
			"GenerateRandom":       reflect.ValueOf(q.GenerateRandom),
			"GenerateRandomID":     reflect.ValueOf(q.GenerateRandomID),
			"GenerateRandomString": reflect.ValueOf(q.GenerateRandomString),
			"NewSitePool":          reflect.ValueOf(q.NewSitePool),
			"PagePath":             reflect.ValueOf(q.PagePath),
		},
		TypedConsts: map[string]ixgo.TypedConst{
			"PluginTypeHTTP": {Typ: reflect.TypeOf(q.PluginTypeHTTP), Value: constant.MakeInt64(int64(q.PluginTypeHTTP))},
			"PluginTypeRPC":  {Typ: reflect.TypeOf(q.PluginTypeRPC), Value: constant.MakeInt64(int64(q.PluginTypeRPC))},
		},
		UntypedConsts: map[string]ixgo.UntypedConst{},
	})
}
