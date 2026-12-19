package protocol

import (
	"io"
)

// Queryer is an interface implemented by all svrquery protocols.
type Queryer interface {
	Query() (Responser, error)
}

// Responser is an interface implemented by types which represent a query response.
type Responser interface {
	NumClients() int64
	MaxClients() int64
}

// Mapper represents something which can return the current map.
type Mapper interface {
	Map() string
}

// ServerNamer represents something which can return the server name.
type ServerNamer interface {
	ServerName() string
}

// BotCounter represents something which can return the number of bot clients.
type BotCounter interface {
	NumBotClients() int64
}

// FrameRater represents something which can return a server frame rate.
type FrameRater interface {
	FrameRate() (float32, bool)
}

// Client is an interface which is implemented by types which can act a query transport.
type Client interface {
	io.ReadWriteCloser
	Key() string
	Address() string
}
