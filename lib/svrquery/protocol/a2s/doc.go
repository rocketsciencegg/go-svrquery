// Package a2s implements the Valve Source Engine A2S query protocol ("a2s").
//
// It supports both Source Engine (0x49) and obsolete GoldSrc (0x6D) A2S_INFO
// responses, S2C_CHALLENGE (0x41) challenge-response retries, Extra Data Flags
// (EDF), Rust >255 player keyword overrides, split-packet reassembly, and
// bzip2-compressed Source split packets, as well as A2S_PLAYER and A2S_RULES
// queries.
//
// Player and rule queries are available by asserting the client's Queryer to [*Queryer]:
//
//	c, err := svrquery.NewClient("a2s", "127.0.0.1:27015")
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//
//	q := c.Queryer.(*a2s.Queryer)
//	players, err := q.QueryPlayers()
package a2s
