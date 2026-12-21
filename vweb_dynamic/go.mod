module github.com/456vv/x/vweb_dynamic

go 1.26.0

replace github.com/traefik/yaegi/v2 v2.0.2 => ./third_party/yaegi_v2

require (
	github.com/456vv/vbody/v2 v2.2.1
	github.com/456vv/vcipher v1.0.0
	github.com/456vv/vconn/v2 v2.3.0
	github.com/456vv/vconnpool/v3 v3.6.5
	github.com/456vv/verifycode v1.0.3
	github.com/456vv/vforward/v2 v2.1.0
	github.com/456vv/vmap/v2 v2.4.2
	github.com/456vv/vweb/v3 v3.6.10
	github.com/456vv/x/db v0.0.0-20261218025624-74747f908d24
	github.com/456vv/x/smtp v0.0.0-20261218025624-74747f908d24
	github.com/456vv/x/sqltable v0.0.0-20261218025624-74747f908d24
	github.com/456vv/x/ticker v0.0.0-20261218025624-74747f908d24
	github.com/456vv/x/watch v0.0.0-20261218025624-74747f908d24
	github.com/goplus/ixgo v1.2.12
	github.com/goplus/reflectx v1.8.6
	github.com/hashicorp/golang-lru/v2 v2.0.7
	github.com/issue9/assert/v4 v4.3.1
	github.com/pelletier/go-toml/v2 v2.4.3
	github.com/samyfodil/wazy v0.9.1
	github.com/tetratelabs/wazero v1.12.0
	github.com/tidwall/gjson v1.21.3
	github.com/tidwall/sjson v1.2.12
	github.com/traefik/yaegi v0.16.3
	github.com/traefik/yaegi/v2 v2.0.2
	golang.org/x/sys v0.51.0
	golang.org/x/tools v0.54.0
	gopkg.in/yaml.v3 v3.0.1
)
