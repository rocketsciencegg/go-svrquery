package a2s

import (
	"github.com/multiplay/go-svrquery/lib/svrquery/protocol"
)

func init() {
	protocol.MustRegister("a2s", newQueryer(nil))
	protocol.MustRegister("a2s-velan", newQueryer(&velanVariant))
}
