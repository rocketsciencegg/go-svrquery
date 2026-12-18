// Package all provides access to all available protocols.
package all

import (
	// Register all known protocols
	_ "github.com/multiplay/go-svrquery/lib/svrquery/protocol/a2s"
	_ "github.com/multiplay/go-svrquery/lib/svrquery/protocol/sqp"
	_ "github.com/multiplay/go-svrquery/lib/svrquery/protocol/titanfall"
)
