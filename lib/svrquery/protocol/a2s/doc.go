// Package a2s implements the Valve Source Engine A2S query protocol ("a2s")
// and protocol variants such as "a2s-velan".
//
// Specification: https://developer.valvesoftware.com/wiki/Server_queries
//
// It supports both Source Engine (0x49) and obsolete GoldSrc (0x6D) A2S_INFO
// responses, S2C_CHALLENGE (0x41) challenge-response retries, Extra Data Flags
// (EDF), automatic handling for The Ship (AppID 2400) and Rust >255 player
// keyword overrides, split-packet reassembly, and bzip2-compressed Source split
// packets, as well as A2S_PLAYER and A2S_RULES queries.
//
// The "a2s-velan" variant additionally interprets the raw Map field as a
// float32 server frame rate exposed via [protocol.FrameRater] and
// [Info.Performance] while preserving [Info.Map].
//
// Player and rule queries are available by asserting the client's Queryer to [*Queryer].
// Call [Queryer.QueryInfo] first when game-specific player extensions (such as [Player.Ship])
// or cached server split-framing detection are desired:
//
//	c, err := svrquery.NewClient("a2s", "127.0.0.1:27015")
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//
//	q := c.Queryer.(*a2s.Queryer)
//	if _, err := q.QueryInfo(); err != nil {
//		return err
//	}
//	players, err := q.QueryPlayers()
package a2s
