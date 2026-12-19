package a2s

const (
	headerSingleUint32 uint32 = 0xFFFFFFFF
	headerSplitUint32  uint32 = 0xFFFFFFFE

	requestInfo   byte = 0x54 // 'T'
	requestPlayer byte = 0x55 // 'U'
	requestRules  byte = 0x56 // 'V'

	responseChallenge byte = 0x41 // 'A' (S2C_CHALLENGE)
	responsePlayer    byte = 0x44 // 'D'
	responseRules     byte = 0x45 // 'E'

	defaultReadBufferSize = 65535

	// infoQueryPayload is the NUL-terminated A2S_INFO request payload.
	infoQueryPayload = "Source Engine Query\x00"

	// invalidChallenge prompts servers to return a valid S2C_CHALLENGE.
	invalidChallenge uint32 = 0xFFFFFFFF

	// compressedFlag is the MSB of a Source split packet ID indicating bzip2 compression.
	compressedFlag uint32 = 0x80000000

	maxChallengeRetries = 4
	maxStaleInfoPackets = 4
	maxSplitPackets     = 128
	maxSplitPacketIDs   = 8
	maxDecompressedSize = 1 << 20 // 1 MiB
	goldSrcMaxAppID     = 200
	theShipAppID        = 2400
)
