package a2s

import "errors"

var (
	errPacketTooShort     = errors.New("a2s: packet too short")
	errInvalidHeader      = errors.New("a2s: invalid packet header")
	errUnexpectedResponse = errors.New("a2s: unexpected response type")
	errTooManyChallenges  = errors.New("a2s: too many challenge responses")
	errSplitPacket        = errors.New("a2s: invalid split packet")
	errDecompression      = errors.New("a2s: decompression failed")
)
