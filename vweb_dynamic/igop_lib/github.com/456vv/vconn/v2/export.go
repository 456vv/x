// export by github.com/goplus/ixgo/cmd/qexp

//go:build igop_lib
// +build igop_lib

package vconn

import (
	q "github.com/456vv/vconn/v2"

	"go/constant"
	"reflect"

	"github.com/goplus/ixgo"
)

func init() {
	ixgo.RegisterPackage(&ixgo.Package{
		Name: "vconn",
		Path: "github.com/456vv/vconn/v2",
		Deps: map[string]string{
			"context":                  "context",
			"errors":                   "errors",
			"fmt":                      "fmt",
			"golang.org/x/sys/windows": "windows",
			"io":                       "io",
			"net":                      "net",
			"os":                       "os",
			"sync":                     "sync",
			"sync/atomic":              "atomic",
			"syscall":                  "syscall",
			"time":                     "time",
			"unsafe":                   "unsafe",
		},
		Interfaces: map[string]reflect.Type{
			"CloseNotifier":   reflect.TypeOf((*q.CloseNotifier)(nil)).Elem(),
			"SafeBlockProber": reflect.TypeOf((*q.SafeBlockProber)(nil)).Elem(),
			"Statuser":        reflect.TypeOf((*q.Statuser)(nil)).Elem(),
		},
		NamedTypes: map[string]reflect.Type{
			"Conn":   reflect.TypeOf((*q.Conn)(nil)).Elem(),
			"Status": reflect.TypeOf((*q.Status)(nil)).Elem(),
		},
		AliasTypes: map[string]reflect.Type{},
		Vars: map[string]reflect.Value{
			"ErrBusy":                 reflect.ValueOf(&q.ErrBusy),
			"ErrDataInitial":          reflect.ValueOf(&q.ErrDataInitial),
			"ErrDataPending":          reflect.ValueOf(&q.ErrDataPending),
			"ErrInUse":                reflect.ValueOf(&q.ErrInUse),
			"ErrLocalClosed":          reflect.ValueOf(&q.ErrLocalClosed),
			"ErrNotReusable":          reflect.ValueOf(&q.ErrNotReusable),
			"ErrNotifyCanceled":       reflect.ValueOf(&q.ErrNotifyCanceled),
			"ErrNotifyLatched":        reflect.ValueOf(&q.ErrNotifyLatched),
			"ErrPeerClosedWithUnread": reflect.ValueOf(&q.ErrPeerClosedWithUnread),
			"ErrPeerDown":             reflect.ValueOf(&q.ErrPeerDown),
			"ErrQuota":                reflect.ValueOf(&q.ErrQuota),
			"ErrUnsupported":          reflect.ValueOf(&q.ErrUnsupported),
			"ErrUnverified":           reflect.ValueOf(&q.ErrUnverified),
		},
		Funcs: map[string]reflect.Value{
			"New":                reflect.ValueOf(q.New),
			"NewData":            reflect.ValueOf(q.NewData),
			"StatusOf":           reflect.ValueOf(q.StatusOf),
			"WrapSafeBlockProbe": reflect.ValueOf(q.WrapSafeBlockProbe),
		},
		TypedConsts: map[string]ixgo.TypedConst{
			"StatusAlive":                {Typ: reflect.TypeOf(q.StatusAlive), Value: constant.MakeInt64(int64(q.StatusAlive))},
			"StatusBusy":                 {Typ: reflect.TypeOf(q.StatusBusy), Value: constant.MakeInt64(int64(q.StatusBusy))},
			"StatusDataInitial":          {Typ: reflect.TypeOf(q.StatusDataInitial), Value: constant.MakeInt64(int64(q.StatusDataInitial))},
			"StatusDataPending":          {Typ: reflect.TypeOf(q.StatusDataPending), Value: constant.MakeInt64(int64(q.StatusDataPending))},
			"StatusInUse":                {Typ: reflect.TypeOf(q.StatusInUse), Value: constant.MakeInt64(int64(q.StatusInUse))},
			"StatusLatched":              {Typ: reflect.TypeOf(q.StatusLatched), Value: constant.MakeInt64(int64(q.StatusLatched))},
			"StatusLocalClosed":          {Typ: reflect.TypeOf(q.StatusLocalClosed), Value: constant.MakeInt64(int64(q.StatusLocalClosed))},
			"StatusPeerClosed":           {Typ: reflect.TypeOf(q.StatusPeerClosed), Value: constant.MakeInt64(int64(q.StatusPeerClosed))},
			"StatusPeerClosedWithUnread": {Typ: reflect.TypeOf(q.StatusPeerClosedWithUnread), Value: constant.MakeInt64(int64(q.StatusPeerClosedWithUnread))},
			"StatusPeerReset":            {Typ: reflect.TypeOf(q.StatusPeerReset), Value: constant.MakeInt64(int64(q.StatusPeerReset))},
			"StatusPeerResetWithUnread":  {Typ: reflect.TypeOf(q.StatusPeerResetWithUnread), Value: constant.MakeInt64(int64(q.StatusPeerResetWithUnread))},
			"StatusQuota":                {Typ: reflect.TypeOf(q.StatusQuota), Value: constant.MakeInt64(int64(q.StatusQuota))},
			"StatusTimeout":              {Typ: reflect.TypeOf(q.StatusTimeout), Value: constant.MakeInt64(int64(q.StatusTimeout))},
			"StatusUnknown":              {Typ: reflect.TypeOf(q.StatusUnknown), Value: constant.MakeInt64(int64(q.StatusUnknown))},
			"StatusUnsupported":          {Typ: reflect.TypeOf(q.StatusUnsupported), Value: constant.MakeInt64(int64(q.StatusUnsupported))},
			"StatusUnverified":           {Typ: reflect.TypeOf(q.StatusUnverified), Value: constant.MakeInt64(int64(q.StatusUnverified))},
		},
		UntypedConsts: map[string]ixgo.UntypedConst{},
	})
}
