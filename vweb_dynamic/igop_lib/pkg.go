//go:build igop_lib
// +build igop_lib

package igop_lib

import(
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/verifycode"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vmap/v2"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vconnpool/v3"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vforward/v2"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vconn/v2"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vbody/v2"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vcipher"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/vweb/v3"

	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/x/sqltable"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/x/smtp"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/x/db"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/x/watch"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/456vv/x/ticker"

	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/tidwall/gjson"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/tidwall/sjson"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/gopkg.in/yaml.v3"
	_ "github.com/456vv/x/vweb_dynamic/igop_lib/github.com/pelletier/go-toml/v2"
)
