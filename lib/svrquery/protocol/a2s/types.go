package a2s

import (
	"fmt"

	"github.com/multiplay/go-svrquery/lib/svrquery/protocol"
)

var (
	_ protocol.Responser   = (*Info)(nil)
	_ protocol.Mapper      = (*Info)(nil)
	_ protocol.ServerNamer = (*Info)(nil)
	_ protocol.BotCounter  = (*Info)(nil)
	_ protocol.FrameRater  = (*Info)(nil)
)

// ServerType represents the type of A2S server.
type ServerType byte

const (
	serverTypeDedicated ServerType = 'd'
	serverTypeListen    ServerType = 'l'
	serverTypeProxy     ServerType = 'p'
)

// String returns a human-readable representation of the server type.
func (s ServerType) String() string {
	switch s {
	case serverTypeDedicated, 'D':
		return "dedicated"
	case serverTypeListen, 'L':
		return "listen"
	case serverTypeProxy, 'P':
		return "proxy"
	default:
		if s >= 0x20 && s <= 0x7E {
			return string(s)
		}
		return fmt.Sprintf("0x%02x", byte(s))
	}
}

// MarshalText implements [encoding.TextMarshaler] for readable JSON/text output.
func (s ServerType) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// Environment represents the operating system of an A2S server.
type Environment byte

const (
	environmentLinux   Environment = 'l'
	environmentWindows Environment = 'w'
	environmentMac     Environment = 'm'
	environmentMacAlt  Environment = 'o'
)

// String returns a human-readable representation of the server OS.
func (e Environment) String() string {
	switch e {
	case environmentLinux, 'L':
		return "linux"
	case environmentWindows, 'W':
		return "windows"
	case environmentMac, 'M', environmentMacAlt, 'O':
		return "mac"
	default:
		if e >= 0x20 && e <= 0x7E {
			return string(e)
		}
		return fmt.Sprintf("0x%02x", byte(e))
	}
}

// MarshalText implements [encoding.TextMarshaler] for readable JSON/text output.
func (e Environment) MarshalText() ([]byte, error) {
	return []byte(e.String()), nil
}

// ResponseType identifies the A2S_INFO response variant.
type ResponseType byte

const (
	// ResponseTypeSource indicates a Source Engine (HL2, 0x49) A2S_INFO response.
	ResponseTypeSource ResponseType = 0x49
	// ResponseTypeGoldSrc indicates an obsolete GoldSrc (HL1, 0x6D) A2S_INFO response.
	ResponseTypeGoldSrc ResponseType = 0x6D
)

// EDF is a bitmask of Extra Data Flags present in a Source A2S_INFO response.
type EDF byte

const (
	// EDFPort indicates the server's game port (uint16) is included.
	EDFPort EDF = 0x80
	// EDFSteamID indicates the server's 64-bit SteamID is included.
	EDFSteamID EDF = 0x10
	// EDFSourceTV indicates the SourceTV port (uint16) and name (string) are included.
	EDFSourceTV EDF = 0x40
	// EDFKeywords indicates the server's keywords/tags string is included.
	EDFKeywords EDF = 0x20
	// EDFGameID indicates the server's 64-bit GameID is included.
	EDFGameID EDF = 0x01
)

// ModInfo holds optional Half-Life mod metadata present in GoldSrc (0x6D) responses when Mod is true.
type ModInfo struct {
	Link         string `json:"link,omitempty"`
	DownloadLink string `json:"download_link,omitempty"`
	Version      uint32 `json:"version"`
	Size         uint32 `json:"size"`
	ServerOnly   bool   `json:"server_only"`
	CustomDLL    bool   `json:"custom_dll"`
}

// ShipInfo holds game-specific fields present in Source (0x49) responses for The Ship (AppID 2400).
type ShipInfo struct {
	Mode      byte `json:"mode"`
	Witnesses byte `json:"witnesses"`
	Duration  byte `json:"duration"`
}

// PerformanceInfo holds optional performance metrics decoded by protocol variants such as a2s-velan.
type PerformanceInfo struct {
	FrameRate    *float32 `json:"frame_rate,omitempty"`
	FrameRateErr error    `json:"-"`
}

// Info represents a parsed A2S_INFO response from a Source (0x49) or GoldSrc (0x6D) server.
type Info struct {
	ResponseType ResponseType `json:"response_type"`
	Address      string       `json:"address,omitempty"`
	Protocol     byte         `json:"protocol"`
	Name         string       `json:"name"`
	MapName      string       `json:"map"`
	Folder       string       `json:"folder"`
	Game         string       `json:"game"`
	AppID        uint16       `json:"app_id,omitempty"`
	Players      int64        `json:"players"`
	MaxPlayers   int64        `json:"max_players"`
	Bots         byte         `json:"bots"`
	ServerType   ServerType   `json:"server_type"`
	Environment  Environment  `json:"environment"`
	Visibility   bool         `json:"visibility"`
	VAC          bool         `json:"vac"`
	Version      string       `json:"version,omitempty"`

	// GoldSrc mod information (populated when ResponseType == ResponseTypeGoldSrc and Mod is true).
	Mod     bool     `json:"mod,omitempty"`
	ModInfo *ModInfo `json:"mod_info,omitempty"`

	// The Ship (AppID 2400) game-specific information (Source only).
	ShipInfo *ShipInfo `json:"ship_info,omitempty"`

	// Optional performance metrics populated by protocol variants such as a2s-velan.
	Performance *PerformanceInfo `json:"performance,omitempty"`

	// Extra Data Flag (EDF) fields (Source only).
	EDF          EDF    `json:"edf,omitempty"`
	Port         uint16 `json:"port,omitempty"`
	SteamID      uint64 `json:"steam_id,omitempty"`
	SourceTVPort uint16 `json:"sourcetv_port,omitempty"`
	SourceTVName string `json:"sourcetv_name,omitempty"`
	Keywords     string `json:"keywords,omitempty"`
	GameID       uint64 `json:"game_id,omitempty"`
}

// NumClients implements [protocol.Responser].
func (i *Info) NumClients() int64 {
	return i.Players
}

// MaxClients implements [protocol.Responser].
func (i *Info) MaxClients() int64 {
	return i.MaxPlayers
}

// Map implements [protocol.Mapper].
func (i *Info) Map() string {
	return i.MapName
}

// ServerName implements [protocol.ServerNamer].
func (i *Info) ServerName() string {
	return i.Name
}

// NumBotClients implements [protocol.BotCounter].
func (i *Info) NumBotClients() int64 {
	return int64(i.Bots)
}

// FrameRate implements [protocol.FrameRater].
func (i *Info) FrameRate() (float32, bool) {
	if i.Performance == nil || i.Performance.FrameRate == nil {
		return 0, false
	}
	return *i.Performance.FrameRate, true
}

// Is reports whether the response matches the given [ResponseType].
func (i *Info) Is(rt ResponseType) bool {
	return i.ResponseType == rt
}

// HasEDF reports whether all bits in flag were present in the response's [EDF] bitmask.
func (i *Info) HasEDF(flag EDF) bool {
	return i.EDF&flag == flag
}

// ShipPlayerInfo holds trailing per-player stats present in A2S_PLAYER responses
// for The Ship (AppID 2400).
type ShipPlayerInfo struct {
	Deaths int32 `json:"deaths"`
	Money  int32 `json:"money"`
}

// Player represents an entry in an A2S_PLAYER (0x44) response.
type Player struct {
	Index    byte    `json:"index"`
	Name     string  `json:"name"`
	Score    int32   `json:"score"`
	Duration float32 `json:"duration"`
	// Ship is populated for The Ship (AppID 2400) when QueryInfo has identified the server.
	Ship *ShipPlayerInfo `json:"ship,omitempty"`
}

// Rule represents a key/value entry in an A2S_RULES (0x45) response.
type Rule struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
